package bleephub

import (
	"crypto"
	"net/http"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

func TestGitHubAppWorkloadFederationChecksPolicyAndEndpoint(t *testing.T) {
	s := newTestServer()
	s.registerGHAppsRoutes()
	admin := s.store.LookupUserByLogin("admin")
	app := s.store.CreateApp(admin.ID, "federated-workload", "", nil, nil)
	key, err := s.oidcKeyE()
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://bleephub.example.test"
	const workflow = "octocat/app/.github/workflows/release.yml@refs/heads/main"
	s.appFederation = &appFederation{
		policies: map[string][]appFederationPolicy{
			app.ClientID: {{RepositoryID: "42", WorkflowRef: workflow, Events: []string{"push"}}},
		},
		verifier: newAppFederationVerifier(origin, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, s.currentTime),
	}
	s.replaceClockNow(func() time.Time { return fixedTestTime })
	for _, tc := range []struct {
		name, path, audience, repoID, event string
		status                              int
	}{
		{"trusted", "/api/v3/app?client_id=" + app.ClientID, origin + "/login/oauth", "42", "push", http.StatusOK},
		{"distinct audience", "/api/v3/app?client_id=" + app.ClientID, "https://other.example.test/login/oauth", "42", "push", http.StatusUnauthorized},
		{"distinct repository", "/api/v3/app?client_id=" + app.ClientID, origin + "/login/oauth", "43", "push", http.StatusUnauthorized},
		{"distinct event", "/api/v3/app?client_id=" + app.ClientID, origin + "/login/oauth", "42", "pull_request", http.StatusUnauthorized},
		{"missing client ID", "/api/v3/app", origin + "/login/oauth", "42", "push", http.StatusUnauthorized},
		{"out of scope", "/api/v3/app/installations?client_id=" + app.ClientID, origin + "/login/oauth", "42", "push", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := signRS256JWT(map[string]interface{}{
				"iss": githubActionsOIDCIssuer, "aud": tc.audience, "sub": "repository-workflow",
				"iat": fixedTestTime.Unix(), "exp": fixedTestTime.Add(5 * time.Minute).Unix(),
				"repository_id": tc.repoID, "workflow_ref": workflow, "event_name": tc.event,
			}, key, "test")
			if err != nil {
				t.Fatal(err)
			}
			rec := serveTestRequest(s, bearerHeader(token), http.MethodGet, tc.path, nil)
			if rec.Code != tc.status {
				t.Fatalf("response = %d %q, want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
}
