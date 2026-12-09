// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package sandboxtoken

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const (
	testIssuer  = "https://api.example.test"
	testSandbox = "7e8f9a0b-aaaa-4bbb-8ccc-dddd11112222"
	testOrg     = "0c9d5b3a-1111-4222-8333-444455556666"
	testProject = "11111111-2222-4333-8444-555566667777"
)

type rig struct {
	t        *testing.T
	key      *ecdsa.PrivateKey
	kid      string
	now      time.Time
	clockMu  sync.Mutex
	status   atomic.Int32
	body     atomic.Value
	requests atomic.Int32
	server   *httptest.Server
	verifier *Verifier
}

func newRig(t *testing.T) *rig {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	r := &rig{t: t, key: key, kid: "key-1", now: time.Unix(1_800_000_000, 0)}
	r.status.Store(http.StatusOK)
	r.body.Store(r.jwks(key, "key-1"))
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.requests.Add(1)
		w.WriteHeader(int(r.status.Load()))
		_, _ = w.Write([]byte(r.body.Load().(string)))
	}))
	t.Cleanup(r.server.Close)
	r.verifier, err = New(Config{Issuer: testIssuer, JWKSURL: r.server.URL, Now: r.clock})
	require.NoError(t, err)
	return r
}

func (r *rig) clock() time.Time {
	r.clockMu.Lock()
	defer r.clockMu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.clockMu.Lock()
	defer r.clockMu.Unlock()
	r.now = r.now.Add(d)
}

func coordinate(n []byte) string {
	padded := make([]byte, 32)
	copy(padded[32-len(n):], n)
	return base64.RawURLEncoding.EncodeToString(padded)
}

func (r *rig) jwks(key *ecdsa.PrivateKey, kid string) string {
	set := map[string]any{"keys": []map[string]any{{
		"kty": "EC", "crv": "P-256", "kid": kid, "alg": "ES256", "use": "sig",
		"x": coordinate(key.X.Bytes()), "y": coordinate(key.Y.Bytes()),
	}}}
	raw, _ := json.Marshal(set)
	return string(raw)
}

func (r *rig) claims() map[string]any {
	now := r.clock().Unix()
	return map[string]any{
		"iss": testIssuer, "aud": Audience, "sub": testSandbox, "org_id": testOrg, "project_id": testProject,
		"region": "ash-1", "scope": "toolbox:exec toolbox:fs", "exp": now + 3600, "iat": now,
		"jti": "22222222-3333-4444-8555-666677778888",
	}
}

func (r *rig) sign(header map[string]any, payload []byte) string {
	if header == nil {
		header = map[string]any{"alg": "ES256", "typ": "at+jwt", "kid": r.kid}
	}
	h, _ := json.Marshal(header)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	sr, ss, err := ecdsa.Sign(rand.Reader, r.key, digest[:])
	require.NoError(r.t, err)
	signature := make([]byte, 64)
	sr.FillBytes(signature[:32])
	ss.FillBytes(signature[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (r *rig) token(change func(map[string]any)) string {
	claims := r.claims()
	if change != nil {
		change(claims)
	}
	payload, _ := json.Marshal(claims)
	return r.sign(nil, payload)
}

func TestVerifyAcceptsAValidToken(t *testing.T) {
	// Given
	r := newRig(t)
	// When
	claims, err := r.verifier.Verify(t.Context(), r.token(nil))
	// Then
	require.NoError(t, err)
	require.Equal(t, testSandbox, claims.Subject)
	require.Equal(t, testOrg, claims.OrgID)
	require.Equal(t, testProject, claims.ProjectID)
	require.True(t, claims.Allows("toolbox:exec"))
	require.True(t, claims.Allows("toolbox:fs"))
	require.False(t, claims.Allows("toolbox:git"))
	require.True(t, r.verifier.Ready())
}

func TestVerifyRefusesTokensItMustNotAccept(t *testing.T) {
	r := newRig(t)
	cases := map[string]func(map[string]any){
		"wrong issuer":        func(c map[string]any) { c["iss"] = "https://other.example.test" },
		"wrong audience":      func(c map[string]any) { c["aud"] = "daytona:api" },
		"audience array":      func(c map[string]any) { c["aud"] = []string{Audience} },
		"issued in future":    func(c map[string]any) { c["iat"] = r.clock().Unix() + 120 },
		"not yet valid":       func(c map[string]any) { c["nbf"] = r.clock().Unix() + 120 },
		"subject not uuid":    func(c map[string]any) { c["sub"] = "sandbox" },
		"no organization":     func(c map[string]any) { delete(c, "org_id") },
		"project not uuid":    func(c map[string]any) { c["project_id"] = "" },
		"no token identifier": func(c map[string]any) { delete(c, "jti") },
		"no region":           func(c map[string]any) { delete(c, "region") },
		"no scope":            func(c map[string]any) { delete(c, "scope") },
		"expired past leeway": func(c map[string]any) { c["iat"], c["exp"] = r.clock().Unix()-600, r.clock().Unix()-61 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := r.verifier.Verify(t.Context(), r.token(change))
			require.ErrorIs(t, err, ErrInvalid)
		})
	}
}

func TestVerifyRefusesADuplicatedClaimInAnyCase(t *testing.T) {
	// Given: the audience twice, the second one the toolbox's.
	r := newRig(t)
	payload := `{"iss":"` + testIssuer + `","aud":"daytona:api","AUD":"daytona:toolbox","sub":"` + testSandbox +
		`","org_id":"` + testOrg + `","project_id":"` + testProject + `","region":"ash-1","scope":"toolbox",` +
		`"exp":` + jsonNumber(r.clock().Unix()+3600) + `,"iat":` + jsonNumber(r.clock().Unix()) +
		`,"jti":"22222222-3333-4444-8555-666677778888"}`
	// When
	_, err := r.verifier.Verify(t.Context(), r.sign(nil, []byte(payload)))
	// Then
	require.ErrorIs(t, err, ErrInvalid)
}

func jsonNumber(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

func TestVerifyRefusesOtherAlgorithmsWithoutFetchingKeys(t *testing.T) {
	r := newRig(t)
	payload, _ := json.Marshal(r.claims())
	for _, header := range []map[string]any{
		{"alg": "RS256", "typ": "at+jwt", "kid": r.kid},
		{"alg": "none", "typ": "at+jwt", "kid": r.kid},
		{"alg": "ES256", "typ": "JWT", "kid": r.kid},
		{"alg": "ES256", "typ": "at+jwt"},
		{"alg": "ES256", "typ": "at+jwt", "kid": r.kid, "crit": []string{"exp"}},
	} {
		_, err := r.verifier.Verify(t.Context(), r.sign(header, payload))
		require.ErrorIs(t, err, ErrInvalid, header)
	}
	require.Zero(t, r.requests.Load())
}

func TestVerifyRefusesAForgedSignature(t *testing.T) {
	// Given: a token signed by a key that is not in the set.
	r := newRig(t)
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	r.key = other
	// When
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	// Then
	require.ErrorIs(t, err, ErrInvalid)
}

func TestUnknownKeyIDFetchesOncePerCooldown(t *testing.T) {
	// Given: a fetched set.
	r := newRig(t)
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	// When: tokens with an unknown key ID arrive inside the cooldown.
	r.kid = "unknown"
	for range 5 {
		_, err = r.verifier.Verify(t.Context(), r.token(nil))
		require.ErrorIs(t, err, ErrInvalid)
	}
	// Then: no fetch beyond the first inside the cooldown; one after it.
	require.EqualValues(t, 1, r.requests.Load())
	r.advance(keyCooldown)
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	require.ErrorIs(t, err, ErrInvalid)
	require.EqualValues(t, 2, r.requests.Load())
}

func TestRotationIsPickedUpAfterTheCooldown(t *testing.T) {
	// Given: a fetched set, then the issuer rotates to a new key.
	r := newRig(t)
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	rotated, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	r.body.Store(r.jwks(rotated, "key-2"))
	r.key, r.kid = rotated, "key-2"
	r.advance(keyCooldown)
	// When
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	// Then
	require.NoError(t, err)
}

func TestKnownKeyKeepsVerifyingWhileTheKeySetIsUnavailable(t *testing.T) {
	// Given: a set past its TTL whose endpoint now fails.
	r := newRig(t)
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	r.advance(keyTTL)
	r.status.Store(http.StatusServiceUnavailable)
	// When / Then: the known key verifies, during and after the failed
	// refresh; an unknown key is unavailable; past the stale limit nothing
	// verifies.
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	r.kid = "unknown"
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	require.ErrorIs(t, err, ErrUnavailable)
	r.kid = "key-1"
	r.advance(keyStaleMax)
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestMalformedKeysDoNotBreakTheSet(t *testing.T) {
	// Given: a set with an off-curve key beside the valid one.
	r := newRig(t)
	var set map[string][]map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.jwks(r.key, "key-1")), &set))
	broken := map[string]any{"kty": "EC", "crv": "P-256", "kid": "broken",
		"x": coordinate([]byte{1}), "y": coordinate([]byte{2})}
	incomplete := map[string]any{"kty": "EC", "crv": "P-256", "x": coordinate([]byte{1})}
	set["keys"] = append([]map[string]any{broken, incomplete}, set["keys"]...)
	raw, _ := json.Marshal(set)
	r.body.Store(string(raw))
	// When
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	// Then
	require.NoError(t, err)
}

func TestASetOfOnlyMalformedKeysKeepsTheCachedKeys(t *testing.T) {
	// Given: a cached set past its TTL, and a refresh whose only key is off
	// the curve.
	r := newRig(t)
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
	r.advance(keyTTL)
	r.body.Store(`{"keys":[{"kty":"EC","crv":"P-256","kid":"key-1","x":"` + coordinate([]byte{1}) + `","y":"` + coordinate([]byte{2}) + `"}]}`)
	// When
	_, err = r.verifier.Verify(t.Context(), r.token(nil))
	// Then
	require.NoError(t, err)
}

func TestACallerThatGivesUpDoesNotAbandonTheFetch(t *testing.T) {
	// Given: a key endpoint that answers after 200 ms.
	r := newRig(t)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(r.jwks(r.key, "key-1")))
	}))
	defer slow.Close()
	verifier, err := New(Config{Issuer: testIssuer, JWKSURL: slow.URL, Now: r.clock})
	require.NoError(t, err)
	// When: the first caller gives up before the answer.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	_, err = verifier.Verify(ctx, r.token(nil))
	cancel()
	require.True(t, errors.Is(err, ErrUnavailable), err)
	close(release)
	// Then: the fetch completes, and the next caller verifies without a new
	// cooldown refusal.
	require.Eventually(t, verifier.Ready, 2*time.Second, 10*time.Millisecond)
	_, err = verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
}

func TestShaped(t *testing.T) {
	require.True(t, Shaped("a.b.c"))
	require.False(t, Shaped("dtn_abc"))
	require.False(t, Shaped(strings.Repeat("a", maxTokenBytes)+".b.c"))
}

func TestVerifyAcceptsExpiryWithinTheLeewayAndAnIssuerWithATrailingSlash(t *testing.T) {
	r := newRig(t)
	_, err := r.verifier.Verify(t.Context(), r.token(func(c map[string]any) {
		c["iat"] = r.clock().Unix() - 120
		c["exp"] = r.clock().Unix() - 30
		c["iss"] = testIssuer + "/"
	}))
	require.NoError(t, err)
}

func TestVerifyRefusesAUnicodeCaseFoldedDuplicateClaim(t *testing.T) {
	// Given: "sub" twice, the second spelled with U+017F, which encoding/json
	// matches to "sub" and would choose.
	r := newRig(t)
	claims := r.claims()
	raw, _ := json.Marshal(claims)
	payload := strings.Replace(string(raw), "{", `{"\u017fub":"`+testOrg+`",`, 1)
	// When
	_, err := r.verifier.Verify(t.Context(), r.sign(nil, []byte(payload)))
	// Then
	require.ErrorIs(t, err, ErrInvalid)
}

func TestVerifyRefusesTrailingDataAfterTheClaims(t *testing.T) {
	r := newRig(t)
	raw, _ := json.Marshal(r.claims())
	_, err := r.verifier.Verify(t.Context(), r.sign(nil, append(raw, []byte(` {"x":1}`)...)))
	require.ErrorIs(t, err, ErrInvalid)
}

func TestVerifyRefusesANonCanonicalSignatureSpelling(t *testing.T) {
	// Given: a valid token whose signature's last character is changed in
	// its unused low bits, which lenient base64 decodes to the same bytes.
	r := newRig(t)
	token := r.token(nil)
	_, err := r.verifier.Verify(t.Context(), token)
	require.NoError(t, err)
	last := token[len(token)-1]
	index := strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", last)
	variant := token[:len(token)-1] + string("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"[index|1])
	if variant == token {
		variant = token[:len(token)-1] + string("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"[index&^1])
	}
	// When
	_, err = r.verifier.Verify(t.Context(), variant)
	// Then
	require.ErrorIs(t, err, ErrInvalid)
}

func TestAKeySetWithoutUsableKeysIsUnavailable(t *testing.T) {
	for name, body := range map[string]string{
		"empty":     `{"keys":[]}`,
		"rsa only":  `{"keys":[{"kty":"RSA","kid":"k","n":"AQAB","e":"AQAB"}]}`,
		"bad types": `{"keys":[{"kty":"EC","crv":"P-256","kid":"k","x":1,"y":2}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.body.Store(body)
			_, err := r.verifier.Verify(t.Context(), r.token(nil))
			require.ErrorIs(t, err, ErrUnavailable)
			require.False(t, r.verifier.Ready())
		})
	}
}

func TestAWronglyTypedKeyDoesNotBreakTheSet(t *testing.T) {
	r := newRig(t)
	var set map[string][]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(r.jwks(r.key, "key-1")), &set))
	set["keys"] = append([]json.RawMessage{json.RawMessage(`{"kty":"EC","crv":"P-256","kid":"bad","x":1}`)}, set["keys"]...)
	raw, _ := json.Marshal(set)
	r.body.Store(string(raw))
	_, err := r.verifier.Verify(t.Context(), r.token(nil))
	require.NoError(t, err)
}

func TestSandboxUUID(t *testing.T) {
	id := "7e8f9a0b-aaaa-4bbb-8ccc-dddd11112222"
	encoded := base58Encode(t, id)
	for _, form := range []string{id, strings.ToUpper(id), "sbx_" + encoded, "sbx_" + encoded + "-us-east-1", encoded} {
		got, ok := SandboxUUID(form)
		require.True(t, ok, form)
		require.Equal(t, id, got, form)
	}
	for _, bad := range []string{"", "sbx_", "sbx_0OIl", "sbx_" + strings.Repeat("z", 23), "{" + id + "}", "urn:uuid:" + id} {
		_, ok := SandboxUUID(bad)
		require.False(t, ok, bad)
	}
}

func base58Encode(t *testing.T, id string) string {
	t.Helper()
	parsed, err := uuid.Parse(id)
	require.NoError(t, err)
	value := new(big.Int).SetBytes(parsed[:])
	var out []byte
	base := big.NewInt(58)
	for value.Sign() > 0 {
		mod := new(big.Int)
		value.DivMod(value, base, mod)
		out = append([]byte{base58Alphabet[mod.Int64()]}, out...)
	}
	return string(out)
}

func TestNewRefusesAnIssuerOfOnlySlashes(t *testing.T) {
	_, err := New(Config{Issuer: "/", JWKSURL: "https://api.example.test/jwks"})
	require.ErrorContains(t, err, "issuer must be set")
}
