package server

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	DefaultGitHubOIDCIssuer  = "https://token.actions.githubusercontent.com"
	DefaultGitHubOIDCJWKSURL = "https://token.actions.githubusercontent.com/.well-known/jwks"
	maxVerifiedJWTCache      = 512
)

type cachedOIDCToken struct {
	token     ScopedToken
	expiresAt int64
}

// GitHubOIDCVerifier validates GitHub Actions RS256 OIDC JWTs using pure Go stdlib
// and maps verified claims to a read-only CI_READ ScopedToken.
type GitHubOIDCVerifier struct {
	Issuer              string
	JWKSURL             string
	Audience            string
	AllowedRepositories map[string]bool
	DefaultNamespace    string
	CacheTTL            time.Duration
	ClockSkew           time.Duration
	Client              *http.Client
	Now                 func() time.Time

	mu            sync.Mutex
	keys          map[string]*rsa.PublicKey
	fetchedAt     time.Time
	verifiedCache map[[32]byte]cachedOIDCToken
}

func NewGitHubOIDCVerifier(audience string, allowedRepos []string, namespace string) *GitHubOIDCVerifier {
	if namespace == "" {
		namespace = "default"
	}
	allowed := make(map[string]bool, len(allowedRepos))
	for _, r := range allowedRepos {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			allowed[trimmed] = true
		}
	}
	return &GitHubOIDCVerifier{
		Issuer:              DefaultGitHubOIDCIssuer,
		JWKSURL:             DefaultGitHubOIDCJWKSURL,
		Audience:            strings.TrimSpace(audience),
		AllowedRepositories: allowed,
		DefaultNamespace:    namespace,
		CacheTTL:            15 * time.Minute,
		ClockSkew:           30 * time.Second,
		Client:              &http.Client{Timeout: 10 * time.Second},
		Now:                 time.Now,
	}
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type githubOIDCClaims struct {
	Iss        string `json:"iss"`
	Sub        string `json:"sub"`
	Aud        any    `json:"aud"`
	Exp        int64  `json:"exp"`
	Nbf        int64  `json:"nbf"`
	Repository string `json:"repository"`
}

func (v *GitHubOIDCVerifier) Verify(rawJWT string) (*ScopedToken, error) {
	nowFn := v.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().Unix()
	skew := int64(v.ClockSkew.Seconds())

	jwtHash := sha256.Sum256([]byte(rawJWT))
	v.mu.Lock()
	if cached, ok := v.verifiedCache[jwtHash]; ok {
		if now-skew < cached.expiresAt {
			tok := cached.token
			v.mu.Unlock()
			return &tok, nil
		}
		delete(v.verifiedCache, jwtHash)
	}
	v.mu.Unlock()

	parts := strings.Split(rawJWT, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid JWT header encoding: %w", err)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return nil, fmt.Errorf("invalid JWT header JSON: %w", err)
	}
	if hdr.Alg != "RS256" || hdr.Kid == "" {
		return nil, fmt.Errorf("unsupported JWT alg/kid: %s/%s", hdr.Alg, hdr.Kid)
	}

	pubKey, err := v.getPublicKey(hdr.Kid)
	if err != nil {
		return nil, err
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid JWT signature encoding: %w", err)
	}
	signingInput := parts[0] + "." + parts[1]
	hashed := sha256.Sum256([]byte(signingInput))
	if err := rsa.VerifyPKCS1v15(pubKey, crypto.SHA256, hashed[:], sigBytes); err != nil {
		return nil, fmt.Errorf("invalid JWT signature: %w", err)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid JWT payload encoding: %w", err)
	}
	var claims githubOIDCClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("invalid JWT payload JSON: %w", err)
	}

	issuer := v.Issuer
	if issuer == "" {
		issuer = DefaultGitHubOIDCIssuer
	}
	if claims.Iss != issuer {
		return nil, fmt.Errorf("unexpected issuer %q", claims.Iss)
	}
	if claims.Exp == 0 || now-skew >= claims.Exp {
		return nil, errors.New("JWT expired")
	}
	if claims.Nbf != 0 && now+skew < claims.Nbf {
		return nil, errors.New("JWT not yet valid")
	}
	if v.Audience != "" && !audienceMatches(claims.Aud, v.Audience) {
		return nil, errors.New("JWT audience mismatch")
	}
	if claims.Repository == "" || (len(v.AllowedRepositories) > 0 && !v.AllowedRepositories[claims.Repository]) {
		return nil, fmt.Errorf("repository %q not allowed for OIDC", claims.Repository)
	}

	ns := v.DefaultNamespace
	if ns == "" {
		ns = "default"
	}
	sub := claims.Sub
	if sub == "" {
		sub = claims.Repository
	}
	tok := ScopedToken{
		Subject:      "github-oidc:" + sub,
		RepositoryID: claims.Repository,
		Namespace:    ns,
		Roles:        []string{RoleCIRead},
	}
	v.mu.Lock()
	if v.verifiedCache == nil {
		v.verifiedCache = make(map[[32]byte]cachedOIDCToken)
	}
	if len(v.verifiedCache) >= maxVerifiedJWTCache {
		// Evict expired entries first; clear if still full to bound memory strictly.
		for k, entry := range v.verifiedCache {
			if now-skew >= entry.expiresAt {
				delete(v.verifiedCache, k)
			}
		}
		if len(v.verifiedCache) >= maxVerifiedJWTCache {
			v.verifiedCache = make(map[[32]byte]cachedOIDCToken)
		}
	}
	v.verifiedCache[jwtHash] = cachedOIDCToken{token: tok, expiresAt: claims.Exp}
	v.mu.Unlock()
	return &tok, nil
}

func audienceMatches(aud any, expected string) bool {
	switch a := aud.(type) {
	case string:
		return a == expected
	case []any:
		for _, item := range a {
			if s, ok := item.(string); ok && s == expected {
				return true
			}
		}
	}
	return false
}

func (v *GitHubOIDCVerifier) getPublicKey(kid string) (*rsa.PublicKey, error) {
	nowFn := v.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := v.CacheTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}

	v.mu.Lock()
	if v.keys != nil && nowFn().Sub(v.fetchedAt) < ttl {
		if k, ok := v.keys[kid]; ok {
			v.mu.Unlock()
			return k, nil
		}
	}
	v.mu.Unlock()

	if err := v.refreshJWKS(); err != nil {
		return nil, err
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	k, ok := v.keys[kid]
	if !ok {
		return nil, fmt.Errorf("JWKS key id %q not found", kid)
	}
	return k, nil
}

func (v *GitHubOIDCVerifier) refreshJWKS() error {
	jwksURL := v.JWKSURL
	if jwksURL == "" {
		jwksURL = DefaultGitHubOIDCJWKSURL
	}
	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Get(jwksURL)
	if err != nil {
		return fmt.Errorf("fetching JWKS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS endpoint returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading JWKS: %w", err)
	}
	var parsed struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("parsing JWKS: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(parsed.Keys))
	for _, k := range parsed.Keys {
		if k.Kty != "RSA" || k.Kid == "" || k.N == "" || k.E == "" {
			continue
		}
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		eVal := int(new(big.Int).SetBytes(eb).Int64())
		if eVal <= 0 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{
			N: new(big.Int).SetBytes(nb),
			E: eVal,
		}
	}
	nowFn := v.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	v.mu.Lock()
	v.keys = keys
	v.fetchedAt = nowFn()
	v.mu.Unlock()
	return nil
}
