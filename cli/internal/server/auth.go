package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

const (
	RoleProducerWrite = "PRODUCER_WRITE"
	RolePromoterBind  = "PROMOTER_BIND"
	RoleCIRead        = "CI_READ"
)

type ScopedToken struct {
	Token        string   `json:"token"`
	Subject      string   `json:"subject"`
	RepositoryID string   `json:"repositoryId"`
	Namespace    string   `json:"namespace"`
	Roles        []string `json:"roles"`
}

func (t ScopedToken) HasRole(role string) bool {
	for _, r := range t.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// authenticate validates Authorization: Bearer <token> (and optionally HTTP Basic Auth
// password for unmodified Gradle HttpBuildCache clients on /cache/).
func (s *ScopedServer) authenticate(r *http.Request, allowBasic bool) *ScopedToken {
	var provided string
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	switch {
	case strings.HasPrefix(auth, "Bearer "):
		provided = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	case allowBasic && strings.HasPrefix(auth, "Basic "):
		if _, pass, ok := r.BasicAuth(); ok {
			provided = strings.TrimSpace(pass)
		}
	}
	if provided == "" {
		s.Metrics.AuthFailures.Add(1)
		return nil
	}
	for i := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(s.Tokens[i].Token), []byte(provided)) == 1 {
			tok := s.Tokens[i]
			return &tok
		}
	}
	if s.OIDCVerifier != nil && strings.Count(provided, ".") == 2 {
		if tok, err := s.OIDCVerifier.Verify(provided); err == nil && tok != nil {
			s.Metrics.OIDCAuthSuccesses.Add(1)
			return tok
		}
	}
	s.Metrics.AuthFailures.Add(1)
	return nil
}
