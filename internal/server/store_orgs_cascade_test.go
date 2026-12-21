package bleephub

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/e6qu/bleephub/gitstore"
	"github.com/e6qu/bleephub/internal/store"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

func TestDeleteOrgWaitsForRepositoryInitialization(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", "")
	t.Setenv("BLEEPHUB_GIT_BUCKET", "")
	st := store.NewStore()
	st.SeedDefaultUser()
	user := st.LookupUserByLogin("admin")
	org := st.CreateOrg(user, "initializing", "Initializing", "")
	if org == nil {
		t.Fatal("create organization")
	}
	started, blocked := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	t.Cleanup(release)
	st.RepoStorageOpen = func(_ context.Context, fullName string) (gitStorage.Storer, error) {
		if fullName == org.Login+"/repo" {
			close(started)
			<-blocked
		}
		return gitstore.OpenMemory(fullName)
	}
	done := make(chan *store.Repo, 1)
	go func() { done <- st.CreateOrgRepo(org, user, "repo", "", false) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("repository creation never reached storage initialization")
	}
	if deleted, err := st.DeleteOrgWithError(org.Login); deleted || err == nil {
		t.Fatalf("deletion raced ahead of repository initialization: %v, %v", deleted, err)
	}
	release()
	if repo := <-done; repo == nil {
		t.Fatal("repository creation failed")
	}
	if deleted, err := st.DeleteOrgWithError(org.Login); !deleted || err != nil {
		t.Fatalf("delete organization after repository creation: %v, %v", deleted, err)
	}
	if repo := st.CreateOrgRepo(org, user, "late", "", false); repo != nil {
		t.Fatal("created a repository for a deleted owner identity")
	}
}

func TestReplacementOrgInitializationWaitsForOldOwnerCleanup(t *testing.T) {
	st := store.NewStore()
	st.ObjectByteStore = &flakyByteStore{}
	st.SeedDefaultUser()
	user := st.LookupUserByLogin("admin")
	org := st.CreateOrg(user, "reused", "Original", "")
	if org == nil {
		t.Fatal("create original organization")
	}
	createOwnerDeletionPackage(t, st, "Organization", org.Login)
	started, blocked := make(chan string, 1), make(chan struct{})
	st.ObjectByteStore = &blockingDeleteByteStore{started: started, release: blocked}
	release := sync.OnceFunc(func() { close(blocked) })
	t.Cleanup(release)
	done := make(chan error, 1)
	go func() {
		_, err := st.DeleteOrgWithError(org.Login)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("organization deletion never reached byte cleanup")
	}
	replacement := st.CreateOrg(user, org.Login, "Replacement", "")
	if replacement == nil {
		t.Fatal("create replacement organization")
	}
	if repo := st.CreateOrgRepo(replacement, user, "repo", "", false); repo != nil {
		t.Fatal("initialized a repository while the previous account's cleanup owned the namespace")
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if repo := st.CreateOrgRepo(replacement, user, "repo", "", false); repo == nil {
		t.Fatal("cleanup did not release the namespace")
	}
}

func createOwnerDeletionPackage(t *testing.T, st *store.Store, ownerType, owner string) string {
	t.Helper()
	if _, ok := st.CreatePackage(ownerType, owner, "npm", "widget", "private"); !ok {
		t.Fatal("create package")
	}
	version, err := st.CreatePackageVersion(ownerType, owner, "npm", "widget", "1.0.0", "", nil,
		[]store.PackageFileInput{{Name: "widget.tgz", ContentBase64: "cGF5bG9hZA=="}})
	if err != nil {
		t.Fatal(err)
	}
	files := st.ListPackageFiles(version.ID)
	if len(files) != 1 {
		t.Fatalf("package has %d files", len(files))
	}
	return files[0].StoragePath
}

func TestGroupCommitPreservesOwnerBytesAfterMetadataFailure(t *testing.T) {
	for _, kind := range []string{"org", "user"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("BLEEPHUB_GROUP_COMMIT", "true")
			p := openTestPersistence(t, t.TempDir())
			t.Cleanup(func() { _ = p.Close() })
			if !p.GroupCommitActive() {
				t.Fatal("group commit is disabled")
			}
			st := store.NewStore()
			bytes := &flakyByteStore{}
			st.ObjectByteStore = bytes
			if err := st.SetPersistence(p); err != nil {
				t.Fatal(err)
			}
			st.SeedDefaultUser()
			user := st.LookupUserByLogin("admin")
			ownerType, login := "User", user.Login
			if kind == "org" {
				org := st.CreateOrg(user, "witness", "Witness", "")
				if org == nil {
					t.Fatal("create organization")
				}
				ownerType, login = "Organization", org.Login
			}
			path := createOwnerDeletionPackage(t, st, ownerType, login)
			if err := p.WaitDurable(t.Context(), p.EnqueuedSeq()); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Db.Exec(`CREATE TRIGGER reject_package_delete BEFORE DELETE ON kv WHEN OLD.bucket = 'package_files' BEGIN SELECT RAISE(ABORT, 'package deletion rejected'); END`); err != nil {
				t.Fatal(err)
			}
			var err error
			if kind == "org" {
				_, err = st.DeleteOrgWithError(login)
			} else {
				st.Mu.Lock()
				_, intent, cascadeErr := st.DeleteUserOwnedResourcesLocked(user)
				st.Mu.Unlock()
				if cascadeErr != nil {
					t.Fatalf("queue user cascade: %v", cascadeErr)
				}
				err = st.FinishUserDeletion(intent)
			}
			if err == nil {
				t.Fatal("cleanup succeeded after the package transaction failed")
			}
			if got := string(bytes.blobs[path]); got != "payload" {
				t.Fatalf("durable package lost its bytes: %q", got)
			}
			if rows, err := p.List("package_files"); err != nil || len(rows) != 1 {
				t.Fatalf("expected the original durable file record: %v, %v", rows, err)
			}
		})
	}
}

func TestOwnerDeletionRecoveryPreservesReplacementOrganization(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "identified journal"
		if legacy {
			name = "legacy journal"
		}
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			bytes := &flakyByteStore{}
			p := openTestPersistence(t, dataDir)
			defer func() { _ = p.Close() }()
			st := store.NewStore()
			st.ObjectByteStore = bytes
			if err := st.SetPersistence(p); err != nil {
				t.Fatal(err)
			}
			st.SeedDefaultUser()
			user := st.LookupUserByLogin("admin")
			org := st.CreateOrg(user, "reused", "Replacement", "")
			if org == nil || st.CreateOrgRepo(org, user, "preserve", "", false) == nil {
				t.Fatal("create replacement namespace")
			}
			path := createOwnerDeletionPackage(t, st, "Organization", org.Login)
			bytes.blobs["old-object"] = []byte("old")
			intent := store.PendingDeletion{
				Kind: "org", Name: org.Login, OrgID: org.ID + 1, StartedAt: org.CreatedAt,
				ObjectKeys: []string{"old-object", path},
			}
			if legacy {
				intent.OrgID = 0
				intent.StartedAt = org.CreatedAt.Add(-time.Hour)
			}
			key := store.PendingOrgDeletionKey(org.Login)
			if err := p.Put(store.PendingDeletionsBucket, key, intent); err != nil {
				t.Fatal(err)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := openTestPersistence(t, dataDir)
			t.Cleanup(func() { _ = reopened.Close() })
			fresh := store.NewStore()
			fresh.ObjectByteStore = bytes
			if err := fresh.SetPersistence(reopened); err != nil {
				t.Fatal(err)
			}
			if live := fresh.GetOrg(org.Login); live == nil || live.ID != org.ID || fresh.GetRepo(org.Login, "preserve") == nil {
				t.Fatal("recovery removed the replacement organization or its repository")
			}
			if string(bytes.blobs[path]) != "payload" || bytes.blobs["old-object"] != nil {
				t.Fatalf("incorrect cleanup of replacement and stale package bytes: %v", bytes.blobs)
			}
			if raw, err := reopened.Get(store.PendingDeletionsBucket, key); err != nil || len(raw) != 0 {
				t.Fatalf("cleanup intent survived recovery: %q, %v", raw, err)
			}
		})
	}
}

func TestSharedRefreshLeavesOrphanedOrgBytesForLeasedRecovery(t *testing.T) {
	dataDir, gitDir := t.TempDir(), t.TempDir()
	t.Setenv("BLEEPHUB_GIT_DIR", gitDir)
	t.Setenv("BLEEPHUB_GIT_BUCKET", "")
	p := openTestPersistence(t, dataDir)
	defer func() { _ = p.Close() }()
	st := store.NewStore()
	if err := st.SetPersistence(p); err != nil {
		t.Fatal(err)
	}
	st.SeedDefaultUser()
	user := st.LookupUserByLogin("admin")
	org := st.CreateOrg(user, "abandoned", "Abandoned", "")
	if org == nil {
		t.Fatal("create organization")
	}
	repo := st.CreateOrgRepo(org, user, "stranded", "", false)
	if repo == nil {
		t.Fatal("create repository")
	}
	intent := store.PendingDeletion{Kind: "org", Name: org.Login, StartedAt: st.CurrentTime()}
	if err := p.Put(store.PendingDeletionsBucket, store.PendingOrgDeletionKey(org.Login), intent); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete("orgs", strconv.Itoa(org.ID)); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	peer := openTestPersistence(t, dataDir)
	peer.Dialect.Name = "dqlite"
	t.Cleanup(func() { _ = peer.Close() })
	fresh := store.NewStore()
	if err := fresh.SetPersistence(peer); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(gitDir, org.Login, repo.Name, "HEAD")
	if _, err := os.Stat(head); err != nil {
		t.Fatalf("shared refresh removed the bytes before acquiring the owner lease: %v", err)
	}
	if raw, err := peer.Get("repos", strconv.Itoa(repo.ID)); err != nil || len(raw) == 0 {
		t.Fatalf("shared refresh changed durable repository metadata: %q, %v", raw, err)
	}
	if err := fresh.RetryRepositoryRecovery(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(head); !os.IsNotExist(err) {
		t.Fatalf("leased recovery did not purge the bytes: %v", err)
	}
	if rows, err := peer.List(store.PendingDeletionsBucket); err != nil || len(rows) != 0 {
		t.Fatalf("cleanup left pending deletion records: %v, %v", rows, err)
	}
}

// STORE-028: deleting an organization must cascade its directly-owned packages
// (reclaiming their file bytes) and cancel its Marketplace purchases, not just
// its repositories/teams/memberships.
func TestDeleteOrgCascadesPackagesAndMarketplace(t *testing.T) {
	st := store.NewStore()
	bs := &flakyByteStore{blobs: map[string][]byte{}, failOn: 0}
	st.ObjectByteStore = bs
	st.SeedDefaultUser()
	admin := st.LookupUserByLogin("admin")
	org := st.CreateOrg(admin, "acme", "Acme", "")
	if org == nil {
		t.Fatal("CreateOrg returned nil")
	}

	// An npm package owned directly by the org (not by a repo), with one version
	// and one file whose bytes live in the object store.
	st.Mu.Lock()
	pkg := &store.Package{ID: 1, Name: "lib", PackageType: "npm", OwnerType: "Organization", OwnerKey: "acme"}
	st.Packages[1] = pkg
	st.PackagesByOwnerKey["acme"] = map[string]*store.Package{store.PackageKey("npm", "lib"): pkg}
	ver := &store.PackageVersion{ID: 10, PackageID: 1}
	st.PackageVersions[10] = ver
	st.PackageVersionsByPackage[1] = map[int]*store.PackageVersion{10: ver}
	file := &store.PackageFile{ID: 100, VersionID: 10, StoragePath: "objkey-1"}
	st.PackageFiles[100] = file
	st.PackageFilesByVersion[10] = map[int]*store.PackageFile{100: file}
	st.Mu.Unlock()
	bs.blobs["objkey-1"] = []byte("payload")

	// A Marketplace purchase held by the org.
	mkey := store.MarketplacePurchaseKey("plan-slug", "Organization", org.ID)
	st.Misc.Mu.Lock()
	st.Misc.MarketplacePurchases[mkey] = &store.MarketplacePurchase{ListingSlug: "plan-slug", AccountType: "Organization", AccountID: org.ID}
	st.Misc.Mu.Unlock()

	if !st.DeleteOrg("acme") {
		t.Fatal("DeleteOrg returned false")
	}

	st.Mu.RLock()
	_, pkgAlive := st.Packages[1]
	ownerIndex := st.PackagesByOwnerKey["acme"]
	_, verAlive := st.PackageVersions[10]
	_, fileAlive := st.PackageFiles[100]
	st.Mu.RUnlock()
	if pkgAlive {
		t.Error("org-owned package row survived org deletion")
	}
	if ownerIndex != nil {
		t.Error("PackagesByOwnerKey entry for the org was not cleared")
	}
	if verAlive {
		t.Error("package version survived org deletion")
	}
	if fileAlive {
		t.Error("package file survived org deletion")
	}
	if _, ok := bs.blobs["objkey-1"]; ok {
		t.Error("package file bytes were not reclaimed from the object store")
	}

	st.Misc.Mu.RLock()
	_, purchaseAlive := st.Misc.MarketplacePurchases[mkey]
	st.Misc.Mu.RUnlock()
	if purchaseAlive {
		t.Error("org Marketplace purchase was not cancelled")
	}
}

func TestDeleteUserCascadesOwnedResources(t *testing.T) {
	st := store.NewStore()
	bs := &flakyByteStore{blobs: map[string][]byte{}, failOn: 0}
	st.ObjectByteStore = bs

	user := &store.User{ID: 2, Login: "bob", Type: "User"}
	st.Mu.Lock()
	st.Users[2] = user
	st.UsersByLogin["bob"] = user
	// A package owned directly by the user, with a version + file in the store.
	pkg := &store.Package{ID: 1, Name: "cli", PackageType: "npm", OwnerType: "User", OwnerKey: "bob"}
	st.Packages[1] = pkg
	st.PackagesByOwnerKey["bob"] = map[string]*store.Package{store.PackageKey("npm", "cli"): pkg}
	ver := &store.PackageVersion{ID: 10, PackageID: 1}
	st.PackageVersions[10] = ver
	st.PackageVersionsByPackage[1] = map[int]*store.PackageVersion{10: ver}
	file := &store.PackageFile{ID: 100, VersionID: 10, StoragePath: "user-objkey"}
	st.PackageFiles[100] = file
	st.PackageFilesByVersion[10] = map[int]*store.PackageFile{100: file}
	st.Memberships["9:2"] = &store.Membership{OrgID: 9, UserID: 2, State: store.MembershipStateActive}
	st.Mu.Unlock()
	bs.blobs["user-objkey"] = []byte("payload")
	mkey := store.MarketplacePurchaseKey("plan-slug", "User", 2)
	st.Misc.Mu.Lock()
	st.Misc.MarketplacePurchases[mkey] = &store.MarketplacePurchase{ListingSlug: "plan-slug", AccountType: "User", AccountID: 2}
	st.Misc.Mu.Unlock()

	st.Mu.Lock()
	_, userIntent, err := st.DeleteUserOwnedResourcesLocked(user)
	st.Mu.Unlock()
	if err != nil {
		t.Fatalf("deleteUserOwnedResourcesLocked: %v", err)
	}
	if err := st.FinishUserDeletion(userIntent); err != nil {
		t.Fatalf("finish user deletion: %v", err)
	}

	st.Mu.RLock()
	_, pkgAlive := st.Packages[1]
	ownerIndex := st.PackagesByOwnerKey["bob"]
	_, memAlive := st.Memberships["9:2"]
	st.Mu.RUnlock()
	if pkgAlive {
		t.Error("user-owned package row survived user deletion")
	}
	if ownerIndex != nil {
		t.Error("PackagesByOwnerKey entry for the user was not cleared")
	}
	if memAlive {
		t.Error("user's org membership survived user deletion")
	}
	if _, ok := bs.blobs["user-objkey"]; ok {
		t.Error("user package bytes were not reclaimed from the object store")
	}
	st.Misc.Mu.RLock()
	_, purchaseAlive := st.Misc.MarketplacePurchases[mkey]
	st.Misc.Mu.RUnlock()
	if purchaseAlive {
		t.Error("user Marketplace purchase was not cancelled")
	}
}
