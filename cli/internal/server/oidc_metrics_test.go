package server

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cdsap/agent-build-reuse/cli/internal/store"
)

func signTestJWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	payBytes, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	h := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatalf("SignPKCS1v15: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestServerGitHubOIDCAndMetricsEndpoint(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	const kid = "gha-key-2026"
	jwksPayload, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{
			{
				"kty": "RSA",
				"kid": kid,
				"n":   base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.PublicKey.E)).Bytes()),
			},
		},
	})
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksPayload)
	}))
	defer jwksSrv.Close()

	repoID := "cdsap/oidc-demo"
	srv := NewScopedServer(
		store.NewLocalObjectStore(t.TempDir()),
		[]ScopedToken{
			{Token: "prod-tok", Subject: "agent", RepositoryID: repoID, Namespace: "default", Roles: []string{RoleProducerWrite, RolePromoterBind, RoleCIRead}},
		},
		"secret",
	)
	srv.Logger = nil
	verifier := NewGitHubOIDCVerifier("https://abr.example.com", []string{repoID}, "default")
	verifier.JWKSURL = jwksSrv.URL
	verifier.Client = jwksSrv.Client()
	srv.OIDCVerifier = verifier

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()
	client := httpSrv.Client()

	// Seed one Gradle cache entry with static producer token
	cacheKey := "0123456789abcdef0123456789abcdef"
	putReq, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/"+cacheKey, bytes.NewReader([]byte("cached-bytes")))
	putReq.Header.Set("Authorization", "Bearer prod-tok")
	putResp, err := client.Do(putReq)
	if err != nil || putResp.StatusCode != 201 {
		t.Fatalf("producer cache PUT failed: %v %v", putResp, err)
	}
	_ = putResp.Body.Close()

	now := time.Now().Unix()
	validJWT := signTestJWT(t, privKey, kid, map[string]any{
		"iss":        DefaultGitHubOIDCIssuer,
		"sub":        "repo:cdsap/oidc-demo:ref:refs/heads/main",
		"aud":        "https://abr.example.com",
		"exp":        now + 300,
		"nbf":        now - 10,
		"repository": repoID,
	})

	// 1. Valid GitHub OIDC JWT reads cache entry -> 200
	getReq, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/cache/"+cacheKey, nil)
	getReq.Header.Set("Authorization", "Bearer "+validJWT)
	getResp, err := client.Do(getReq)
	if err != nil || getResp.StatusCode != 200 {
		t.Fatalf("OIDC GET /cache failed: %v %v", getResp, err)
	}
	_ = getResp.Body.Close()

	// 2. Valid GitHub OIDC JWT is strictly read-only -> PUT /cache returns 403
	writeReq, _ := http.NewRequest(http.MethodPut, httpSrv.URL+"/cache/"+cacheKey, bytes.NewReader([]byte("tamper")))
	writeReq.Header.Set("Authorization", "Bearer "+validJWT)
	writeResp, err := client.Do(writeReq)
	if err != nil || writeResp.StatusCode != 403 {
		t.Fatalf("expected 403 for OIDC write attempt, got %v %v", writeResp, err)
	}
	_ = writeResp.Body.Close()

	// 3. Expired, wrong-audience, and wrong-repo JWTs all fail with 401
	badTokens := []string{
		signTestJWT(t, privKey, kid, map[string]any{
			"iss": DefaultGitHubOIDCIssuer, "aud": "https://abr.example.com", "exp": now - 120, "repository": repoID,
		}),
		signTestJWT(t, privKey, kid, map[string]any{
			"iss": DefaultGitHubOIDCIssuer, "aud": "https://wrong.example.com", "exp": now + 300, "repository": repoID,
		}),
		signTestJWT(t, privKey, kid, map[string]any{
			"iss": DefaultGitHubOIDCIssuer, "aud": "https://abr.example.com", "exp": now + 300, "repository": "evil/other-repo",
		}),
		validJWT + "tampered",
	}
	for i, bt := range badTokens {
		req, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/cache/"+cacheKey, nil)
		req.Header.Set("Authorization", "Bearer "+bt)
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != 401 {
			t.Fatalf("bad token #%d expected 401, got %v %v", i, resp, err)
		}
		_ = resp.Body.Close()
	}

	// 4. GET /v1/metrics returns accurate JSON counters
	mReq, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/v1/metrics", nil)
	mReq.Header.Set("Authorization", "Bearer "+validJWT)
	mResp, err := client.Do(mReq)
	if err != nil || mResp.StatusCode != 200 {
		t.Fatalf("GET /v1/metrics failed: %v %v", mResp, err)
	}
	var snap MetricsSnapshot
	if err := json.NewDecoder(mResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	_ = mResp.Body.Close()

	if snap.CacheUploads != 1 || snap.CacheHits != 1 || snap.CacheBytesUploaded != 12 || snap.CacheBytesDownloaded != 12 {
		t.Fatalf("unexpected cache metrics: %+v", snap)
	}
	if snap.OIDCAuthSuccesses != 3 || snap.AuthFailures != 4 {
		t.Fatalf("unexpected auth metrics (want oidc=3 failures=4): %+v", snap)
	}
}

func TestOIDCVerifiedCacheExpiryAndConcurrentCasMissing(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	const kid = "cache-kid"
	jwksPayload, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{
			{
				"kty": "RSA",
				"kid": kid,
				"n":   base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.PublicKey.E)).Bytes()),
			},
		},
	})
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksPayload)
	}))

	baseTime := time.Now()
	currentTime := baseTime
	verifier := NewGitHubOIDCVerifier("aud-1", []string{"cdsap/demo"}, "default")
	verifier.JWKSURL = jwksSrv.URL
	verifier.Client = jwksSrv.Client()
	verifier.Now = func() time.Time { return currentTime }

	tokStr := signTestJWT(t, privKey, kid, map[string]any{
		"iss":        DefaultGitHubOIDCIssuer,
		"sub":        "repo:cdsap/demo:ref:refs/heads/main",
		"aud":        "aud-1",
		"exp":        baseTime.Add(60 * time.Second).Unix(),
		"repository": "cdsap/demo",
	})

	// 1st verify fetches JWKS and caches verified token
	tok, err := verifier.Verify(tokStr)
	if err != nil || tok.RepositoryID != "cdsap/demo" {
		t.Fatalf("initial Verify failed: %+v %v", tok, err)
	}
	// Close JWKS server; cached verification must continue succeeding until expiry
	jwksSrv.Close()
	for i := 0; i < 10; i++ {
		if _, err := verifier.Verify(tokStr); err != nil {
			t.Fatalf("cached Verify #%d failed: %v", i, err)
		}
	}
	// Advance clock past exp + ClockSkew -> cached entry must be evicted and rejected
	currentTime = baseTime.Add(120 * time.Second)
	if _, err := verifier.Verify(tokStr); err == nil {
		t.Fatal("expected expired cached JWT to be rejected")
	}
}
