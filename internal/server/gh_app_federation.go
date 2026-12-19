package bleephub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/e6qu/bleephub/internal/store"
)

const githubActionsOIDCIssuer = "https://token.actions.githubusercontent.com"

type appFederationPolicy struct {
	RepositoryID string   `json:"repository_id"`
	WorkflowRef  string   `json:"workflow_ref"`
	Events       []string `json:"events"`
}

type appFederation struct {
	policies map[string][]appFederationPolicy
	verifier *oidc.IDTokenVerifier
}

func loadAppFederation(ctx context.Context, raw, externalURL string, now func() time.Time) (*appFederation, error) {
	if raw == "" {
		return nil, nil
	}
	base, err := url.Parse(externalURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.Path != "" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("app federation requires BLEEPHUB_EXTERNAL_URL to be an HTTPS origin")
	}
	var policies map[string][]appFederationPolicy
	if err := json.Unmarshal([]byte(raw), &policies); err != nil || len(policies) == 0 {
		return nil, errors.New("expected a JSON object of app client IDs and federation policies")
	}
	for clientID, rules := range policies {
		if strings.TrimSpace(clientID) == "" || len(rules) == 0 {
			return nil, errors.New("a federation policy must name an app client ID and at least one trusted workflow")
		}
		for _, rule := range rules {
			repoID, err := strconv.ParseUint(rule.RepositoryID, 10, 64)
			if err != nil || repoID == 0 || !strings.Contains(rule.WorkflowRef, "@refs/heads/") || len(rule.Events) == 0 || slices.Contains(rule.Events, "") {
				return nil, fmt.Errorf("invalid federation policy for app %q", clientID)
			}
		}
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), githubActionsOIDCIssuer+"/.well-known/jwks")
	return &appFederation{policies: policies, verifier: newAppFederationVerifier(externalURL, keys, now)}, nil
}

func newAppFederationVerifier(externalURL string, keys oidc.KeySet, now func() time.Time) *oidc.IDTokenVerifier {
	return oidc.NewVerifier(githubActionsOIDCIssuer, keys, &oidc.Config{
		ClientID: externalURL + "/login/oauth", SupportedSigningAlgs: []string{oidc.RS256}, Now: now,
	})
}

// workloadAppRequest restricts the OIDC credential to GitHub's five exchange
// and discovery endpoints. Ordinary app JWTs keep their existing privileges.
func workloadAppRequest(r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/v3/")
	if !ok {
		return false
	}
	parts := strings.Split(path, "/")
	switch r.Method {
	case http.MethodPost:
		return len(parts) == 4 && parts[0] == "app" && parts[1] == "installations" && parts[3] == "access_tokens"
	case http.MethodGet:
		return path == "app" ||
			len(parts) == 3 && (parts[0] == "orgs" || parts[0] == "users") && parts[2] == "installation" ||
			len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation"
	}
	return false
}

func (s *Server) isFederatedAppRequest(r *http.Request) bool {
	if s.appFederation == nil || !workloadAppRequest(r) {
		return false
	}
	scheme, value := authScheme(r.Header.Get("Authorization"))
	return scheme == "bearer" && looksLikeJWT(value) && len(s.appFederation.policies[r.URL.Query().Get("client_id")]) > 0
}

func (s *Server) federatedApp(w http.ResponseWriter, r *http.Request) *store.App {
	clientID := r.URL.Query().Get("client_id")
	app := s.store.GetAppByClientID(clientID)
	if app != nil {
		_, raw := authScheme(r.Header.Get("Authorization"))
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		token, err := s.appFederation.verifier.Verify(ctx, raw)
		if err == nil {
			var claims struct {
				RepositoryID string `json:"repository_id"`
				WorkflowRef  string `json:"workflow_ref"`
				Event        string `json:"event_name"`
			}
			if token.Claims(&claims) == nil {
				for _, rule := range s.appFederation.policies[clientID] {
					if claims.RepositoryID == rule.RepositoryID && claims.WorkflowRef == rule.WorkflowRef && slices.Contains(rule.Events, claims.Event) {
						return app
					}
				}
			}
		} else {
			var networkError *url.Error
			if errors.As(err, &networkError) || errors.Is(err, context.DeadlineExceeded) {
				writeGHError(w, http.StatusServiceUnavailable, "Workload federation is temporarily unavailable")
				return nil
			}
		}
	}
	writeGHError(w, http.StatusUnauthorized, "Federated credential authentication failed")
	return nil
}
