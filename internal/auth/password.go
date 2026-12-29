package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	// PasswordFileName is where a generated password is written, inside the
	// data directory.
	PasswordFileName = "admin-password"

	minPassword = 12
	maxPassword = 1024
)

// argon2id parameters recommended by OWASP: 19 MiB, 2 passes, 1 lane.
const (
	argonMemory = 19 * 1024
	argonTime   = 2
	argonLanes  = 1
	saltLen     = 16
	keyLen      = 32
)

func hashPassword(password string) string {
	salt := make([]byte, saltLen)
	rand.Read(salt) // never fails, by its documentation
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonLanes, keyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonLanes, enc.EncodeToString(salt), enc.EncodeToString(key))
}

// checkPassword reports whether the password matches the hash. A hash made
// with other parameters does not match, so it gets replaced at startup.
func checkPassword(hash, password string) bool {
	want := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, argonMemory, argonTime, argonLanes)
	rest, ok := strings.CutPrefix(hash, want)
	if !ok {
		return false
	}
	s, k, _ := strings.Cut(rest, "$")
	salt, err1 := base64.RawStdEncoding.DecodeString(s)
	key, err2 := base64.RawStdEncoding.DecodeString(k)
	if err1 != nil || err2 != nil || len(salt) != saltLen || len(key) != keyLen {
		return false
	}
	return subtle.ConstantTimeCompare(key, argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonLanes, keyLen)) == 1
}

// loadPassword returns the admin password and, if it is a generated one, the
// file it is in. Errors never contain a password.
func loadPassword(o Options) (password, generated string, err error) {
	if o.Password != "" && o.PasswordFile != "" {
		return "", "", errors.New("set either the admin password or an admin password file, not both")
	}
	password = o.Password
	path := o.PasswordFile
	if password == "" && path == "" {
		path = filepath.Join(o.DataDir, PasswordFileName)
		generated = path
		if err := generatePassword(path); err != nil {
			return "", "", fmt.Errorf("generate an admin password: %w", err)
		}
	}
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", "", fmt.Errorf("admin password file: %w", err)
		}
		password = strings.TrimRight(string(raw), "\r\n")
	}
	if len(password) < minPassword || len(password) > maxPassword {
		return "", "", fmt.Errorf("the admin password must have %d to %d characters", minPassword, maxPassword)
	}
	return password, generated, nil
}

// generatePassword creates the file unless it exists.
func generatePassword(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	_, err = f.WriteString(rand.Text() + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}
