package bleephub

import (
	"strings"
	"testing"
)

func TestPersistentServerStorageRequiresDurableGitAndObjectBytes(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", "")
	t.Setenv("BLEEPHUB_GIT_BUCKET", "")
	if err := validatePersistentServerStorage(true); err == nil {
		t.Fatal("expected missing durable git storage to fail")
	} else if !strings.Contains(err.Error(), "git storage is in-memory") {
		t.Fatalf("git storage error = %v", err)
	}

	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	if err := validatePersistentServerStorage(false); err == nil {
		t.Fatal("expected missing object byte storage to fail")
	} else if !strings.Contains(err.Error(), "service byte storage is not object-backed") ||
		!strings.Contains(err.Error(), "release assets") ||
		!strings.Contains(err.Error(), "container-registry blobs") ||
		!strings.Contains(err.Error(), "CodeQL database archives") ||
		!strings.Contains(err.Error(), "CodeQL variant-analysis query packs") ||
		!strings.Contains(err.Error(), "artifact attestation bundles") {
		t.Fatalf("object byte storage error = %v", err)
	}

	if err := validatePersistentServerStorage(true); err != nil {
		t.Fatalf("valid durable storage rejected: %v", err)
	}
}

func TestDisposableDiskStorage(t *testing.T) {
	tests := []struct {
		name, flag, gitDir, dataDir, persist, dqlite, wantError string
	}{
		{name: "implicit local mode", gitDir: "/git", dataDir: "/data", persist: "true"},
		{name: "memory", flag: "true"},
		{name: "remote metadata", flag: "true", persist: "true", dqlite: " https://dqlite.example "},
		{name: "invalid flag", flag: "tru", wantError: "BLEEPHUB_DISPOSABLE_DISK"},
		{name: "local repositories", flag: "true", gitDir: "/git", wantError: "BLEEPHUB_GIT_DIR"},
		{name: "local bytes", flag: "true", dataDir: "/data", wantError: "BLEEPHUB_DATA_DIR"},
		{name: "local database", flag: "true", persist: "true", dqlite: " ", wantError: "BLEEPHUB_DQLITE_SERVERS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BLEEPHUB_DISPOSABLE_DISK", tt.flag)
			t.Setenv("BLEEPHUB_GIT_DIR", tt.gitDir)
			t.Setenv("BLEEPHUB_DATA_DIR", tt.dataDir)
			t.Setenv("BLEEPHUB_PERSIST", tt.persist)
			t.Setenv("BLEEPHUB_DQLITE_SERVERS", tt.dqlite)
			err := validateDisposableDisk()
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("validation error = %v, want %s", err, tt.wantError)
			}
		})
	}
}
