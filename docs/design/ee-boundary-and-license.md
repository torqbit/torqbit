# Enterprise boundary and license

> **Status: L1 to L4 approved on 2026-12-29.** L5 and L6 are open.
> Items marked **[fixed]** come from the implementation prompt or an earlier decision. Items marked **[proposal]** were suggested in the draft; apart from L1 to L4 they are engineering choices that can still change before the first license is issued. This is an engineering document, not legal text.

## 1. Decisions

| # | Question | Decision |
|---|---|---|
| L1 | Which features are paid? | **Approved:** the list in section 3 |
| L2 | Grace period after expiry | **Approved:** 14 days |
| L3 | What happens after the grace period? | **Approved:** paid features stop. Everything open source keeps working and no data is deleted |
| L4 | Are limits such as cluster count enforced? | **Approved:** no. They are shown in `license status` only |
| L5 | Who holds the signing key, and where? | Open. It must never be in this repository or its CI |
| L6 | Legal text of `ee/LICENSE` | Open. A placeholder says it is pending |

## 2. The boundary

- **[fixed]** Everything outside `ee/` is Apache 2.0. `ee/` has its own terms (see `/LICENSE`).
- **[fixed]** Core code never imports `ee/`. `ee/` may import core.
- **[fixed]** The default build contains no code from `ee/`. `go build -tags ee` adds it.
- **[fixed]** Core defines interfaces in `internal/ext/` with working open-source defaults: a single local admin, an audit sink that does nothing and a notifier that does nothing.
- **[proposal]** The only place where the two meet is a file in `cmd/torqbit` (`edition_ee.go`) whose build constraint is exactly `//go:build ee`. It registers the `ee/` implementations.
- **[proposal]** Existing open-source features never move behind the license.

```
cmd/torqbit ──(only with -tags ee)──> ee/
     │                                 │
     └──────────> internal/... <───────┘
```

`internal/boundary` checks the import rule. It runs with `go test ./...`, and alone with `make boundary`.

## 3. Feature names

**[approved]** These names go into tokens, so they cannot be renamed once a license is issued. None is implemented yet.

| Name | Feature |
|---|---|
| `sso` | Single sign-on |
| `scim` | User provisioning |
| `rbac` | Roles beyond the single admin |
| `audit_log` | Audit log |
| `multi_cluster` | Rollup across clusters |
| `alerts` | Alert delivery |
| `chargeback` | Cost allocation reports |

An unknown name in a token is ignored, so an older binary accepts a newer license.

## 4. Token format

**[fixed]** Signed with Ed25519 and verified offline. Torqbit never contacts a server to check a license.

**[proposal]** One line of text:

```
torqbit-license-v1.<payload>.<signature>
```

- `payload` is JSON, encoded as base64url without padding.
- `signature` is the Ed25519 signature of the exact text before the second dot (`torqbit-license-v1.<payload>`), encoded the same way.
- The signature is verified before the JSON is parsed.
- Tokens over 16 KiB are rejected.

```json
{
  "id": "lic_example_0001",
  "key_id": "placeholder",
  "customer": "Example Corp",
  "features": ["sso", "audit_log"],
  "limits": {"clusters": 5},
  "issued_at": "2027-01-01T00:00:00Z",
  "not_before": "2027-01-01T00:00:00Z",
  "expires_at": "2028-01-01T00:00:00Z"
}
```

`id`, `key_id`, `customer`, `features`, `issued_at` and `expires_at` are required. `not_before` defaults to `issued_at`. Times are RFC 3339 in UTC. Unknown fields are ignored.

### Keys

- **[fixed]** The binary embeds a public key that is clearly marked as a placeholder until a real one exists.
- **[proposal]** The binary holds a list of public keys by `key_id`, so a key can be replaced without invalidating existing licenses. `key_id` is inside the signed payload, so every embedded key is tried first and `key_id` must then match the one that verified.
- **[proposal]** Enterprise releases are built with `-tags ee,release`, which does not compile while the placeholder key is still embedded.
- **[fixed]** Tests generate their own key pair.

## 5. States

**[proposal]** `Has(feature)` is true only in the states `valid` and `grace`, and only for features listed in the token.

| State | When | Paid features | Shown to the admin |
|---|---|---|---|
| `none` | No license configured | Off | Nothing |
| `not_yet_valid` | Before `not_before` | Off | Start date |
| `valid` | Until `expires_at` | On | Notice in the last 30 days |
| `grace` | Up to 14 days after `expires_at` | On | Warning with the end date |
| `expired` | After the grace period | Off | How to renew |
| `invalid` | Bad signature, format or key | Off | The reason, never the token |

A missing, expired or invalid license never stops Torqbit from starting, and never affects auditing, the gateway or stored findings.

## 6. Loading

- **[proposal]** `TORQBIT_LICENSE_FILE` or `server.license_file` names a file, for example a mounted Kubernetes Secret. The token itself is not accepted as a flag or in `quotas.yaml`.
- **[fixed]** The file is reloaded without a restart.
- **[proposal]** The content is read again every 60 seconds. This also works for Kubernetes Secrets, which are replaced through symlinks.
- **[proposal]** If a new file is invalid, the previous license stays in use until its own expiry, and a warning is logged.
- **[fixed]** The token is never logged or stored in the database.

## 7. `torqbit license status`

**[fixed]** The command exists in every build. **[proposal]** Output and exit codes:

```
State:     valid
Customer:  Example Corp
License:   lic_example_0001
Features:  audit_log, sso
Limits:    clusters 5 (not enforced)
Expires:   2028-01-01 (365 days left)
```

| Exit code | Meaning |
|---|---|
| 0 | `none`, `valid` or `grace` |
| 1 | `not_yet_valid`, `expired` or `invalid` |

In a build without `-tags ee`, it adds: "This build does not include enterprise features."

## 8. Limits of this design

- The core is open source, so a license check can be patched out. The signature proves who issued a license; it is not copy protection.
- Checks use the system clock.
- There is no online revocation. A leaked license works until it expires, so terms should be short.

## 9. Phase 2 acceptance checks

- [x] `go test ./...` and `go test -tags ee ./...` pass.
- [x] The default binary contains no `ee/` package (`go list -deps ./cmd/torqbit`).
- [x] The boundary check fails when a core package imports `ee/`.
- [x] Tampered payload, tampered signature, wrong key, oversized token and malformed input are all `invalid`.
- [x] State changes are tested exactly at `not_before`, `expires_at` and the end of the grace period.
- [x] Replacing the license file takes effect without a restart.
- [x] No token appears in logs, errors or the database.
- [x] `ee/` holds only a README and a placeholder `LICENSE`, with no features.
