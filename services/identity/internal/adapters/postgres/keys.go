package postgres

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/identity/internal/app"
)

// Keys keeps the ES256 signing keys in signing_keys (identity TSD §5.6): it signs with
// the ACTIVE key and publishes every PUBLISHED, ACTIVE and RETIRING key in the JWKS.
// Private keys are sealed by Crypto (KMS in production). Rotation is not built yet: the
// first start creates one ACTIVE key.
type Keys struct {
	Pool   *pgxpool.Pool
	Crypto app.Crypto

	mu       sync.Mutex
	kid      string
	priv     *ecdsa.PrivateKey
	loadedAt time.Time
}

var _ app.Signer = (*Keys)(nil)

const keyAAD = "signing_key"

// Ensure creates an ACTIVE key if there is none. Replicas starting together serialise on
// an advisory lock, so exactly one key is created.
func (k *Keys) Ensure(ctx context.Context) error {
	return pgdb.InTx(ctx, k.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema() || ':signing_keys'))`); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE state = 'ACTIVE'`).Scan(&n); err != nil || n > 0 {
			return err
		}
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		raw, err := priv.Bytes()
		if err != nil {
			return err
		}
		pubRaw, err := priv.PublicKey.Bytes()
		if err != nil {
			return err
		}
		sum := sha256.Sum256(pubRaw)
		kid := base64.RawURLEncoding.EncodeToString(sum[:12])
		jwk, err := authn.PublicJWK(kid, &priv.PublicKey)
		if err != nil {
			return err
		}
		sealed, err := k.Crypto.Seal(raw, keyAAD+"/"+kid)
		if err != nil {
			return err
		}
		pub, _ := json.Marshal(jwk)
		_, err = tx.Exec(ctx, `INSERT INTO signing_keys (kid, alg, public_jwk, private_enc, state, publish_at, activate_at)
			VALUES ($1, 'ES256', $2, $3, 'ACTIVE', now(), now())`, kid, pub, sealed)
		if err == nil {
			slog.InfoContext(ctx, "signing key created", "kid", kid)
		}
		return err
	})
}

// active returns the signing key, re-reading it each minute so a rotation reaches every
// replica.
func (k *Keys) active(ctx context.Context) (string, *ecdsa.PrivateKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.priv != nil && time.Since(k.loadedAt) < time.Minute {
		return k.kid, k.priv, nil
	}
	var kid string
	var sealed []byte
	err := k.Pool.QueryRow(ctx, `SELECT kid, private_enc FROM signing_keys WHERE state = 'ACTIVE'`).Scan(&kid, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, errors.New("identity: no ACTIVE signing key")
	}
	if err != nil {
		if k.priv != nil { // keep signing with the last key through a database blip
			return k.kid, k.priv, nil
		}
		return "", nil, err
	}
	if kid != k.kid {
		raw, err := k.Crypto.Open(sealed, keyAAD+"/"+kid)
		if err != nil {
			return "", nil, fmt.Errorf("identity: open signing key %s: %w", kid, err)
		}
		priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
		if err != nil {
			return "", nil, err
		}
		k.kid, k.priv = kid, priv
	}
	k.loadedAt = time.Now()
	return k.kid, k.priv, nil
}

// Sign implements app.Signer.
func (k *Keys) Sign(ctx context.Context, c authn.Claims) (string, error) {
	kid, priv, err := k.active(ctx)
	if err != nil {
		return "", err
	}
	t := jwt.NewWithClaims(jwt.SigningMethodES256, c)
	t.Header["kid"] = kid
	return t.SignedString(priv)
}

// JWKS returns the published keys.
func (k *Keys) JWKS(ctx context.Context) (authn.JWKS, error) {
	rows, err := k.Pool.Query(ctx, `SELECT public_jwk FROM signing_keys
		WHERE state IN ('PUBLISHED','ACTIVE','RETIRING') ORDER BY publish_at`)
	if err != nil {
		return authn.JWKS{}, err
	}
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (authn.JWK, error) {
		var j authn.JWK
		err := r.Scan(&j)
		return j, err
	})
	return authn.JWKS{Keys: keys}, err
}
