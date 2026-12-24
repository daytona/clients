// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type oauthJWKS struct {
	auth        *Authenticator
	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	until       time.Time
	nextAttempt time.Time
	flights     authFlights[struct{}]
}

// ready reports whether a key set was ever fetched. An outage of the key set
// affects every replica alike, so it fails OAuth requests one by one (key)
// and leaves the pods in service for API-key callers, who never need it.
func (j *oauthJWKS) ready() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.keys) > 0
}

func (j *oauthJWKS) warmup(ctx context.Context) error {
	return j.refresh(ctx, "")
}

func (j *oauthJWKS) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	j.mu.Lock()
	key := j.keys[kid]
	fresh := j.auth.options.Now().Before(j.until)
	j.mu.Unlock()
	j.auth.observe("jwks", fresh && key != nil)
	if fresh && key != nil {
		return key, nil
	}
	if err := j.refresh(ctx, kid); err != nil {
		// A bounded outage grace applies only to an already-known key after a
		// failed refresh, never to a key removed by a successful rotation.
		j.mu.Lock()
		key := j.keys[kid]
		grace := j.auth.options.Now().Before(j.until.Add(5 * time.Minute))
		j.mu.Unlock()
		if ctx.Err() == nil && grace && key != nil {
			return key, nil
		}
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.auth.options.Now().Before(j.until) {
		return nil, authUnavailable()
	}
	if key := j.keys[kid]; key != nil {
		return key, nil
	}
	return nil, invalidBearer()
}

func (j *oauthJWKS) refresh(ctx context.Context, kid string) error {
	_, err := j.flights.do(ctx, "jwks", func(ctx context.Context) (struct{}, error) {
		j.mu.Lock()
		now := j.auth.options.Now()
		fresh := now.Before(j.until)
		if fresh && (kid == "" || j.keys[kid] != nil) {
			j.mu.Unlock()
			return struct{}{}, nil
		}
		if now.Before(j.nextAttempt) {
			j.mu.Unlock()
			if fresh {
				return struct{}{}, nil
			}
			return struct{}{}, authUnavailable()
		}
		j.nextAttempt = now.Add(30 * time.Second)
		j.mu.Unlock()
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		keys, err := j.fetch(fetchCtx)
		if err != nil {
			if ctx.Err() != nil {
				j.mu.Lock()
				j.nextAttempt = time.Time{}
				j.mu.Unlock()
			}
			return struct{}{}, err
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		j.keys, j.until = keys, j.auth.options.Now().Add(time.Hour)
		return struct{}{}, nil
	})
	return err
}

type oauthJWK struct {
	Type      string   `json:"kty"`
	KeyID     string   `json:"kid"`
	Algorithm string   `json:"alg"`
	Use       string   `json:"use"`
	KeyOps    []string `json:"key_ops"`
	N         string   `json:"n"`
	E         string   `json:"e"`
}

func (j *oauthJWKS) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	endpoint := strings.TrimRight(j.auth.options.OAuthIssuer, "/") + "/oauth2/jwks"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, authUnavailable()
	}
	response, err := oauthHTTP(j.auth.options.OAuthTransport).Do(req)
	if err != nil {
		return nil, authUnavailable()
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, authUnavailable()
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return nil, authUnavailable()
	}
	var document struct {
		Keys []oauthJWK `json:"keys"`
	}
	if json.Unmarshal(body, &document) != nil || len(document.Keys) > 128 {
		return nil, authUnavailable()
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, wire := range document.Keys {
		if wire.Type != "RSA" || wire.Algorithm != "" && wire.Algorithm != "RS256" || wire.Use != "" && wire.Use != "sig" {
			continue
		}
		if wire.KeyOps != nil && !slices.Contains(wire.KeyOps, "verify") {
			continue
		}
		n, nErr := base64.RawURLEncoding.DecodeString(wire.N)
		e, eErr := base64.RawURLEncoding.DecodeString(wire.E)
		if nErr != nil || eErr != nil || len(n) > 1024 || len(e) > 4 || len(e) == 0 || len(n) == 0 ||
			n[0] == 0 || e[0] == 0 || wire.KeyID == "" || len(wire.KeyID) > 256 || keys[wire.KeyID] != nil {
			return nil, authUnavailable()
		}
		modulus := new(big.Int).SetBytes(n)
		exponent := new(big.Int).SetBytes(e).Int64()
		if modulus.BitLen() < 2048 || modulus.Bit(0) != 1 || exponent < 3 || exponent > 1<<31-1 || exponent%2 == 0 {
			return nil, authUnavailable()
		}
		keys[wire.KeyID] = &rsa.PublicKey{N: modulus, E: int(exponent)}
	}
	if len(keys) == 0 {
		return nil, authUnavailable()
	}
	return keys, nil
}
