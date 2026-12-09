// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package sandboxtoken

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	// The platform's own windows, so this server and the toolbox proxy pick
	// up rotations and fail closed on the same schedule.
	keyTTL      = 5 * time.Minute
	keyCooldown = time.Minute
	// keyStaleMax is how long a known key keeps verifying after the last
	// successful fetch while refreshes fail, so a brief outage of the key
	// endpoint does not refuse keys still in memory. A new key ID still
	// needs a fetch.
	keyStaleMax = time.Hour
	maxKeySet   = 64 << 10
)

type keySet struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu        sync.Mutex
	keys      map[string]*ecdsa.PublicKey
	fetchedAt time.Time
	attempted time.Time
	failed    bool
	// flight is closed when the running refresh has recorded its result.
	flight chan struct{}
}

func newKeySet(url string, client *http.Client, now func() time.Time) *keySet {
	return &keySet{url: url, client: client, now: now}
}

func (k *keySet) ready() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !k.fetchedAt.IsZero()
}

func (k *keySet) warmup(ctx context.Context) error {
	k.mu.Lock()
	fresh := !k.fetchedAt.IsZero() && k.now().Sub(k.fetchedAt) < keyTTL
	k.mu.Unlock()
	if fresh {
		return nil
	}
	if err := k.refresh(ctx); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.failed {
		return ErrUnavailable
	}
	return nil
}

// key returns the key for kid, refreshing the set at most once per cooldown.
func (k *keySet) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	if key, err, done := k.cached(kid); done {
		return key, err
	}
	if err := k.refresh(ctx); err != nil {
		return nil, err
	}
	key, err, _ := k.cached(kid)
	if key == nil && err == nil {
		err = ErrInvalid
	}
	return key, err
}

// cached answers from memory when it can: a fresh known key; a stale known
// key while refreshes fail (up to keyStaleMax); inside the cooldown, a
// refusal (an unknown key from a fresh, healthy set is invalid; anything else
// is unavailable). done false means a refresh is due.
func (k *keySet) cached(kid string) (*ecdsa.PublicKey, error, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	key := k.keys[kid]
	fresh := !k.fetchedAt.IsZero() && now.Sub(k.fetchedAt) < keyTTL
	if fresh && key != nil {
		return key, nil, true
	}
	if key != nil && k.failed && now.Sub(k.fetchedAt) < keyStaleMax {
		return key, nil, true
	}
	if !k.attempted.IsZero() && now.Sub(k.attempted) < keyCooldown {
		if fresh && !k.failed {
			return nil, ErrInvalid, true
		}
		return nil, ErrUnavailable, true
	}
	return nil, nil, false
}

// refresh fetches the set once for every concurrent caller. The fetch runs
// as its own goroutine and records its result even when every caller has
// gone, so a disconnecting caller can neither cancel it nor leave a cooldown
// without keys.
func (k *keySet) refresh(ctx context.Context) error {
	k.mu.Lock()
	flight := k.flight
	if flight == nil {
		if !k.attempted.IsZero() && k.now().Sub(k.attempted) < keyCooldown {
			k.mu.Unlock()
			return nil
		}
		flight = make(chan struct{})
		k.flight = flight
		go k.fetch(flight)
	}
	k.mu.Unlock()
	select {
	case <-flight:
		return nil
	case <-ctx.Done():
		return ErrUnavailable
	}
}

func (k *keySet) fetch(flight chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	keys, err := k.download(ctx)
	k.mu.Lock()
	k.attempted = k.now()
	if err != nil {
		k.failed = true
	} else {
		k.keys, k.fetchedAt, k.failed = keys, k.attempted, false
	}
	k.flight = nil
	k.mu.Unlock()
	close(flight)
}

type jwk struct {
	KeyType string   `json:"kty"`
	KeyID   string   `json:"kid"`
	Curve   string   `json:"crv"`
	X       string   `json:"x"`
	Y       string   `json:"y"`
	Alg     string   `json:"alg"`
	Use     string   `json:"use"`
	KeyOps  []string `json:"key_ops"`
}

func (k *keySet) download(ctx context.Context) (map[string]*ecdsa.PublicKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	response, err := k.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxKeySet {
		return nil, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxKeySet+1))
	if err != nil || len(body) > maxKeySet {
		return nil, ErrUnavailable
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if json.Unmarshal(body, &set) != nil {
		return nil, ErrUnavailable
	}
	keys := map[string]*ecdsa.PublicKey{}
	for _, raw := range set.Keys {
		// Each key on its own, so one with a wrongly typed field is skipped
		// rather than failing the set.
		var entry jwk
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		if entry.KeyType != "EC" || entry.Alg != "" && entry.Alg != "ES256" || entry.Use != "" && entry.Use != "sig" ||
			entry.KeyOps != nil && !slices.Contains(entry.KeyOps, "verify") {
			continue
		}
		// A signing key without its ID, on another curve, or off the curve is
		// skipped, so it cannot take the valid keys of the set down with it.
		key := p256Key(entry)
		if entry.KeyID == "" || key == nil {
			continue
		}
		// A duplicated key ID is ambiguous: refuse the whole set.
		if _, taken := keys[entry.KeyID]; taken {
			return nil, ErrUnavailable
		}
		keys[entry.KeyID] = key
	}
	// A set with no usable signing key (empty, all malformed, or only other
	// key types) is a broken response or a misconfigured URL, never a
	// rotation to no keys: keep the cached keys and stay unready.
	if len(keys) == 0 {
		return nil, ErrUnavailable
	}
	return keys, nil
}

func p256Key(entry jwk) *ecdsa.PublicKey {
	if entry.Curve != "P-256" {
		return nil
	}
	x, errX := base64.RawURLEncoding.DecodeString(entry.X)
	y, errY := base64.RawURLEncoding.DecodeString(entry.Y)
	if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
		return nil
	}
	point := append(append([]byte{4}, x...), y...)
	// ecdh refuses points off the curve and the point at infinity.
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return nil
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
}
