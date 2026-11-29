package bleephub

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestGenerateRepositoryFromTemplate(t *testing.T) {
	template := createRepoWriteRepo(t, true)

	// Generating from a repository that is not a template is rejected.
	resp := ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken,
		map[string]interface{}{"name": template + "-copy"})
	requireStatus(t, resp, 400)

	resp = ghPatch(t, "/api/v3/repos/admin/"+template, defaultToken, map[string]interface{}{"is_template": true})
	requireStatus(t, resp, 200)

	newName := template + "-gen"
	resp = ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken, map[string]interface{}{
		"name":        newName,
		"description": "generated from template",
		"private":     true,
	})
	repo := decodeJSONWithStatus(t, resp, 201)
	if repo["full_name"] != "admin/"+newName {
		t.Fatalf("full_name = %v, want admin/%s", repo["full_name"], newName)
	}
	if repo["private"] != true {
		t.Fatalf("private = %v, want true", repo["private"])
	}
	if repo["default_branch"] != "main" {
		t.Fatalf("default_branch = %v, want main", repo["default_branch"])
	}
	gqlResp := ghPost(t, "/api/graphql", defaultToken, map[string]interface{}{
		"query": `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){templateRepository{name,nameWithOwner,owner{login}}}}`,
		"variables": map[string]interface{}{
			"owner": "admin",
			"name":  newName,
		},
	})
	gqlData := decodeJSONWithStatus(t, gqlResp, 200)
	data, _ := gqlData["data"].(map[string]interface{})
	gqlRepo, _ := data["repository"].(map[string]interface{})
	templateRepo, _ := gqlRepo["templateRepository"].(map[string]interface{})
	if templateRepo == nil {
		t.Fatalf("templateRepository = nil, want admin/%s", template)
	}
	if templateRepo["name"] != template || templateRepo["nameWithOwner"] != "admin/"+template {
		t.Fatalf("templateRepository = %v, want admin/%s", templateRepo, template)
	}

	// The template's files exist in the generated repo as real git content.
	resp = ghGet(t, "/api/v3/repos/admin/"+newName+"/contents/README.md", defaultToken)
	contents := decodeJSONWithStatus(t, resp, 200)
	if contents["name"] != "README.md" {
		t.Fatalf("contents name = %v, want README.md", contents["name"])
	}

	// The generated history is exactly one fresh initial commit, not the
	// template's history.
	resp = ghGet(t, "/api/v3/repos/admin/"+newName+"/commits", defaultToken)
	commits := decodeJSONWithStatus2xxArray(t, resp, 200)
	if len(commits) != 1 {
		t.Fatalf("generated repo has %d commits, want 1", len(commits))
	}
	commit, _ := commits[0]["commit"].(map[string]interface{})
	if commit == nil || commit["message"] != "Initial commit" {
		t.Fatalf("initial commit = %v, want message Initial commit", commits[0])
	}

	// A taken name is a validation failure.
	resp = ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken,
		map[string]interface{}{"name": newName})
	requireStatus(t, resp, 422)

	// Name is required.
	resp = ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken, map[string]interface{}{})
	requireStatus(t, resp, 422)

	// Unknown template repo → 404.
	resp = ghPost(t, "/api/v3/repos/admin/definitely-not-a-repo/generate", defaultToken,
		map[string]interface{}{"name": "whatever"})
	requireStatus(t, resp, 404)
}

// The repository-list responses carry is_template, which is how a client
// (e.g. the create-repo dialog's "Repository template" dropdown) discovers the
// templates a viewer can generate from — GitHub exposes no dedicated
// list-templates endpoint.
func TestRepoListSurfacesIsTemplate(t *testing.T) {
	name := createRepoWriteRepo(t, true)
	resp := ghPatch(t, "/api/v3/repos/admin/"+name, defaultToken, map[string]interface{}{"is_template": true})
	requireStatus(t, resp, 200)

	// Every page: the suite's shared server gives admin more than a page of
	// repositories, and where this one falls depends on what ran before it.
	var found map[string]interface{}
	for page := 1; found == nil; page++ {
		repos := decodeJSONArray(t, ghGet(t, fmt.Sprintf("/api/v3/user/repos?per_page=100&page=%d", page), defaultToken))
		if len(repos) == 0 {
			break
		}
		for _, r := range repos {
			if r["full_name"] == "admin/"+name {
				found = r
				break
			}
		}
	}
	if found == nil {
		t.Fatalf("repo admin/%s not present in GET /user/repos", name)
	}
	if found["is_template"] != true {
		t.Fatalf("is_template = %v, want true (list response must expose is_template)", found["is_template"])
	}
}

func TestGenerateRepositoryFromTemplate_OrgOwner(t *testing.T) {
	template := createRepoWriteRepo(t, true)
	resp := ghPatch(t, "/api/v3/repos/admin/"+template, defaultToken, map[string]interface{}{"is_template": true})
	requireStatus(t, resp, 200)

	org := createTestOrg(t)
	newName := template + "-org-gen"
	resp = ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken, map[string]interface{}{
		"owner": org,
		"name":  newName,
	})
	repo := decodeJSONWithStatus(t, resp, 201)
	if repo["full_name"] != org+"/"+newName {
		t.Fatalf("full_name = %v, want %s/%s", repo["full_name"], org, newName)
	}
	resp = ghGet(t, "/api/v3/repos/"+org+"/"+newName+"/contents/README.md", defaultToken)
	requireStatus(t, resp, 200)

	// An unknown owner account is rejected.
	resp = ghPost(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken, map[string]interface{}{
		"owner": "nobody-here",
		"name":  template + "-nope",
	})
	requireStatus(t, resp, 403)
}

// TestAGeneratedRepositoryHoldsOnlyWhatTheTemplateTipsHold pins what
// generation copies. The template's history is not carried over, so neither
// may a file it held once and no longer does: upload-pack serves any object a
// repository holds to whoever names its id, so a copied object of the
// template's past would be readable through every repository generated from
// it.
func TestAGeneratedRepositoryHoldsOnlyWhatTheTemplateTipsHold(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	template := s.createRepoWriteRepo(t, true)
	stor := s.store.GetGitStorage("admin", template)
	sig := repoSignature("admin", "admin@bleephub.invalid")
	past := "a secret the template once held\n"
	if _, err := createFileCommit(stor, "main", "secret.txt", past, "add", sig); err != nil {
		t.Fatal(err)
	}
	if _, err := deleteFileCommit(stor, "main", "secret.txt", "remove", sig, plumbing.ZeroHash, nil); err != nil {
		t.Fatal(err)
	}
	pastBlob := plumbing.ComputeHash(plumbing.BlobObject, []byte(past))
	if err := stor.HasEncodedObject(pastBlob); err != nil {
		t.Fatalf("premise: the template does not hold its past file: %v", err)
	}

	requireStatus(t, s.patch(t, "/api/v3/repos/admin/"+template, defaultToken, map[string]interface{}{"is_template": true}), 200)
	generated := template + "-tips"
	decodeJSONWithStatus(t, s.post(t, "/api/v3/repos/admin/"+template+"/generate", defaultToken, map[string]interface{}{"name": generated}), 201)

	generatedStor := s.store.GetGitStorage("admin", generated)
	if err := generatedStor.HasEncodedObject(pastBlob); !errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("the generated repository holds a file of the template's past (%v)", err)
	}
	head, err := generatedStor.Reference(plumbing.NewBranchReferenceName("main"))
	if err != nil {
		t.Fatal(err)
	}
	commit, err := object.GetCommit(generatedStor, head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commit.File("README.md"); err != nil {
		t.Fatalf("the generated repository lacks the template's README: %v", err)
	}
}

func TestGenerateRepositoryFromTemplateSetsCustomProperties(t *testing.T) {
	t.Parallel()
	s := newIsolatedServer(t)
	template := s.createRepoWriteRepo(t, true)
	templateURL := "/api/v3/repos/admin/" + template
	requireStatus(t, s.patch(t, templateURL, defaultToken, map[string]bool{"is_template": true}), 200)
	org := s.createTestOrg(t)
	requireStatus(t, s.put(t, "/api/v3/orgs/"+org+"/properties/schema/environment", defaultToken, map[string]interface{}{
		"value_type": "single_select", "allowed_values": []string{"development", "production"},
	}), 200)
	body := map[string]interface{}{
		"owner": org, "name": "generated-with-properties",
		"custom_properties": map[string]string{"environment": "typo"},
	}
	requireStatus(t, s.post(t, templateURL+"/generate", defaultToken, body), 422)
	url := "/api/v3/repos/" + org + "/generated-with-properties"
	requireStatus(t, s.get(t, url, defaultToken), 404)
	body["custom_properties"] = map[string]string{"environment": "production"}
	requireStatus(t, s.post(t, templateURL+"/generate", defaultToken, body), 201)
	props := decodeJSONArray(t, s.get(t, url+"/properties/values", defaultToken))
	if len(props) != 1 || props[0]["property_name"] != "environment" || props[0]["value"] != "production" {
		t.Fatalf("generated property values = %v", props)
	}
}
