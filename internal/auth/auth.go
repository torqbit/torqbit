// Package auth signs the single local admin in and checks API requests.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/torqbit/torqbit/internal/ext"
	"github.com/torqbit/torqbit/internal/store"
)

const (
	// CookieName is the session cookie.
	CookieName = "torqbit_session"
	// CSRFHeader must repeat the session's CSRF token on requests that
	// change something.
	CSRFHeader = "X-CSRF-Token"

	sessionLength = 12 * time.Hour
	tokenPrefix   = "tqb_"
)

// Errors for callers to tell apart.
var (
	ErrNotSignedIn   = errors.New("sign in first")
	ErrWrongPassword = errors.New("wrong password")
)

// Options configures a Service.
type Options struct {
	Password     string // from the environment
	PasswordFile string // e.g. a mounted Secret
	DataDir      string // for a generated password
	Logger       *slog.Logger
}

// Service checks passwords, sessions and API tokens.
type Service struct {
	db       *store.Store
	hash     string
	now      func() time.Time
	attempts limiter
	hashing  chan struct{} // argon2 needs 19 MiB, so one at a time
}

// New loads the admin password, or generates one on first start. A changed
// password signs everyone out.
func New(ctx context.Context, db *store.Store, o Options) (*Service, error) {
	password, generated, err := loadPassword(o)
	if err != nil {
		return nil, err
	}
	hash, err := db.AdminHash(ctx)
	if err != nil {
		return nil, err
	}
	if !checkPassword(hash, password) {
		hash = hashPassword(password)
		if err := db.SetAdminHash(ctx, hash); err != nil {
			return nil, err
		}
	}
	if generated != "" && o.Logger != nil {
		o.Logger.Info("no admin password is configured; using the generated one", "file", generated)
	}
	return &Service{db: db, hash: hash, now: time.Now, hashing: make(chan struct{}, 1)}, nil
}

// Identity is who makes a request.
type Identity struct {
	User  ext.User
	Actor string // for logs: the user, or the API token used
	// The rest is only set for sessions.
	Session   bool
	CSRFToken string
	ExpiresAt time.Time
	tokenHash string
}

// Login checks the password and starts a session. remoteAddr limits how
// often one client can fail; TooManyAttempts says when to try again.
func (s *Service) Login(ctx context.Context, password, remoteAddr string) (cookie string, id Identity, err error) {
	client := clientKey(remoteAddr)
	// Count the attempt first, so parallel guesses cannot slip through.
	if wait := s.attempts.take(client, s.now()); wait > 0 {
		return "", id, TooManyAttempts{wait}
	}
	select {
	case s.hashing <- struct{}{}:
	case <-ctx.Done():
		return "", id, ctx.Err()
	}
	ok := len(password) <= maxPassword && checkPassword(s.hash, password)
	<-s.hashing
	if !ok {
		return "", id, ErrWrongPassword
	}
	s.attempts.reset(client)

	cookie = randomToken()
	expires := s.now().Add(sessionLength)
	if err := s.db.CreateSession(ctx, hashToken(cookie), expires); err != nil {
		return "", id, err
	}
	return cookie, sessionIdentity(cookie, expires.Truncate(time.Second).UTC()), nil
}

// Logout ends the session of id.
func (s *Service) Logout(ctx context.Context, id Identity) error {
	if !id.Session {
		return nil
	}
	return s.db.DeleteSession(ctx, id.tokenHash)
}

// Authenticate finds out who makes a request. A request with an
// Authorization header is judged by that alone.
func (s *Service) Authenticate(r *http.Request) (Identity, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, tok, _ := strings.Cut(h, " ")
		if !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(tok, tokenPrefix) {
			return Identity{}, ErrNotSignedIn
		}
		t, err := s.db.UseAPIToken(r.Context(), hashToken(tok))
		if errors.Is(err, store.ErrNotFound) {
			err = ErrNotSignedIn
		}
		if err != nil {
			return Identity{}, err
		}
		return Identity{User: admin, Actor: "token:" + t.Name}, nil
	}
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return Identity{}, ErrNotSignedIn
	}
	expires, err := s.db.Session(r.Context(), hashToken(c.Value))
	if errors.Is(err, store.ErrNotFound) {
		err = ErrNotSignedIn
	}
	if err != nil {
		return Identity{}, err
	}
	return sessionIdentity(c.Value, expires), nil
}

// CheckCSRF reports whether a request that changes something really comes
// from the signed-in page. API tokens are never sent by a browser on its own.
func (id Identity) CheckCSRF(r *http.Request) bool {
	return !id.Session || subtle.ConstantTimeCompare([]byte(r.Header.Get(CSRFHeader)), []byte(id.CSRFToken)) == 1
}

// CreateToken makes an API token. The secret cannot be read again later.
func (s *Service) CreateToken(ctx context.Context, name string) (store.APIToken, string, error) {
	secret := tokenPrefix + randomToken()
	t, err := s.db.CreateAPIToken(ctx, name, hashToken(secret))
	return t, secret, err
}

var admin = ext.User{ID: ext.AdminID, Name: "Admin"}

// sessionIdentity derives the CSRF token from the cookie, which scripts on
// other sites cannot read.
func sessionIdentity(cookie string, expires time.Time) Identity {
	return Identity{User: admin, Actor: admin.ID, Session: true, CSRFToken: hashToken("csrf\x00" + cookie), ExpiresAt: expires, tokenHash: hashToken(cookie)}
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails, by its documentation
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashToken needs no salt or slow hash: tokens are 256 random bits.
func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}
