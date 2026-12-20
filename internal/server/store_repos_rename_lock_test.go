package bleephub

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/e6qu/bleephub/internal/gitbackend"
	"github.com/e6qu/bleephub/internal/store"
	"github.com/go-git/go-git/v5/plumbing"
)

func TestObjectStoreRenamePreservesUnregisteredDestinationBytes(t *testing.T) {
	for _, tc := range []struct {
		name, destination string
		manifest          bool
	}{
		{"repository", "admin/target", true},
		{"wiki", "admin/target.wiki.git", true},
		{"no manifest", "admin/target", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := newFakeObjectStoreForTest(t)
			t.Setenv("BLEEPHUB_GIT_BUCKET", "bleephub-test")
			t.Setenv("BLEEPHUB_GIT_DIR", "")
			resetGitObjectStoreForTest(t)
			gitbackend.StoreCache.Mu.Lock()
			gitbackend.StoreCache.Store = objects
			gitbackend.StoreCache.Inited = true
			gitbackend.StoreCache.Mu.Unlock()
			p := openTestPersistence(t, t.TempDir())
			t.Cleanup(func() { _ = p.Close() })
			st := store.NewStore()
			if err := st.SetPersistence(p); err != nil {
				t.Fatal(err)
			}
			st.SeedDefaultUser()
			if st.CreateRepo(st.LookupUserByLogin("admin"), "source", "", false) == nil {
				t.Fatal("create source")
			}
			if _, err := objects.OpenOrInitRepository("admin/source.wiki.git"); err != nil {
				t.Fatal(err)
			}
			if tc.manifest {
				if _, err := objects.OpenOrInitRepository(tc.destination); err != nil {
					t.Fatal(err)
				}
			}
			key := "git/" + tc.destination + "/objects/pack/unregistered.pack"
			putS3RawObject(t, objects, key, []byte("pre-existing object"))
			if st.RenameRepo("admin", "source", "target") {
				t.Fatal("rename accepted a populated destination")
			}
			if got := string(getS3RawObject(t, objects, key)); got != "pre-existing object" {
				t.Fatalf("existing destination content = %q", got)
			}
			if raw, err := p.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/target")); err != nil || len(raw) != 0 {
				t.Fatalf("destination check created a cleanup intent: %q, %v", raw, err)
			}
			old, err := objects.ExistingRepository("admin/source")
			if err != nil {
				t.Fatal(err)
			}
			if err := old.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/unchanged")); err != nil {
				t.Fatalf("source was frozen after refusing the rename: %v", err)
			}
			if !st.RenameRepo("admin", "source", "free") {
				t.Fatal("refused rename left the source reserved")
			}
		})
	}
}

func TestGroupCommitRepoDeleteKeepsGitBytesAfterMetadataFailure(t *testing.T) {
	t.Setenv("BLEEPHUB_GROUP_COMMIT", "true")
	t.Setenv("BLEEPHUB_GIT_BUCKET", "")
	gitDir := t.TempDir()
	t.Setenv("BLEEPHUB_GIT_DIR", gitDir)
	p := openTestPersistence(t, t.TempDir())
	t.Cleanup(func() { _ = p.Close() })
	st := store.NewStore()
	if err := st.SetPersistence(p); err != nil {
		t.Fatal(err)
	}
	st.SeedDefaultUser()
	if st.CreateRepo(st.LookupUserByLogin("admin"), "source", "", false) == nil {
		t.Fatal("create repository")
	}
	if err := p.WaitDurable(t.Context(), p.EnqueuedSeq()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Db.Exec(`CREATE TRIGGER reject_purge BEFORE INSERT ON kv WHEN NEW.bucket = 'pending_deletions' BEGIN SELECT RAISE(ABORT, 'delete commit rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteRepo("admin", "source"); err == nil {
		t.Fatal("delete succeeded after the transaction failed")
	}
	if _, err := os.Stat(filepath.Join(gitDir, "admin", "source", "HEAD")); err != nil {
		t.Fatalf("durable repository lost its Git bytes: %v", err)
	}
}

func TestGroupCommitRenameProtectsObjectsUntilMetadataIsDurable(t *testing.T) {
	for _, stage := range []string{"intent", "cutover"} {
		t.Run(stage, func(t *testing.T) {
			t.Setenv("BLEEPHUB_GROUP_COMMIT", "true")
			p := openTestPersistence(t, t.TempDir())
			t.Cleanup(func() { _ = p.Close() })
			if !p.GroupCommitActive() {
				t.Fatal("group commit is disabled")
			}
			st := store.NewStore()
			if err := st.SetPersistence(p); err != nil {
				t.Fatal(err)
			}
			st.SeedDefaultUser()
			if st.CreateRepo(st.LookupUserByLogin("admin"), "source", "", false) == nil {
				t.Fatal("create repository")
			}
			if err := p.WaitDurable(t.Context(), p.EnqueuedSeq()); err != nil {
				t.Fatal(err)
			}
			rejectIntent := `CREATE TRIGGER reject_rename BEFORE INSERT ON kv WHEN NEW.bucket = 'pending_renames' BEGIN SELECT RAISE(ABORT, 'intent commit rejected'); END`
			rejectCutover := `CREATE TRIGGER reject_rename BEFORE UPDATE ON kv WHEN NEW.bucket = 'pending_renames' BEGIN SELECT RAISE(ABORT, 'cutover commit rejected'); END`
			if stage == "intent" {
				if _, err := p.Db.Exec(rejectIntent); err != nil {
					t.Fatal(err)
				}
			}
			copied := false
			st.RepoPrefixCopy = func(_, _ string) error {
				copied = true
				raw, err := p.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/target"))
				if err != nil || len(raw) == 0 {
					t.Fatalf("copy started without a durable intent: %q, %v", raw, err)
				}
				_, err = p.Db.Exec(rejectCutover)
				return err
			}
			st.RepoPrefixDelete = func(prefix string) error {
				t.Fatalf("purged %q after a failed metadata commit", prefix)
				return nil
			}
			var failure any
			func() {
				defer func() { failure = recover() }()
				if st.RenameRepo("admin", "source", "target") {
					t.Fatal("rename reported success after a failed commit")
				}
			}()
			if stage == "intent" {
				if copied || failure != nil {
					t.Fatalf("failed intent started copy = %v, panic = %v", copied, failure)
				}
			} else if _, ok := failure.(*store.PersistenceFailure); !copied || !ok {
				t.Fatalf("failed cutover copied = %v, panic = %v", copied, failure)
			}
			if st.GetRepoByFullName("admin/source") == nil || st.GetRepoByFullName("admin/target") != nil {
				t.Fatal("failed persistence changed the live route")
			}
		})
	}
}

// TestRenameRepoObjectCopyDoesNotHoldStoreLock proves the STORE-013 property for
// rename: the slow object-prefix copy runs outside the global store lock, an
// unrelated read proceeds while it blocks, and the metadata swap + old-prefix
// purge + intent clearing all happen correctly once the copy completes.
func TestRenameRepoObjectCopyDoesNotHoldStoreLock(t *testing.T) {
	st := store.NewStore()
	st.SeedDefaultUser()
	admin := st.UsersByLogin["admin"]
	if st.CreateRepo(admin, "rename-lock", "", false) == nil {
		t.Fatal("create repository")
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var copied [2]string
	st.RepoPrefixCopy = func(oldFull, newFull string) error {
		copied[0], copied[1] = oldFull, newFull
		close(started)
		<-release
		return nil
	}
	purged := make(chan string, 1)
	st.RepoPrefixDelete = func(fullName string) error {
		purged <- fullName
		return nil
	}

	done := make(chan bool, 1)
	go func() { done <- st.RenameRepo("admin", "rename-lock", "renamed") }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("rename never reached the object-prefix copy")
	}

	// The copy is blocked; the store lock must be free for unrelated work.
	readDone := make(chan struct{})
	go func() {
		_ = st.LookupUserByLogin("admin")
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("object-prefix copy retained the global store lock")
	}

	close(release)
	if !<-done {
		t.Fatal("rename returned false")
	}

	if copied[0] != "admin/rename-lock" || copied[1] != "admin/renamed" {
		t.Fatalf("copied prefixes = %v, want [admin/rename-lock admin/renamed]", copied)
	}
	st.Mu.Lock()
	_, oldStillThere := st.ReposByName["admin/rename-lock"]
	live, newThere := st.ReposByName["admin/renamed"]
	reserved := st.PendingRepoCreations["admin/renamed"] != 0
	st.Mu.Unlock()
	if oldStillThere {
		t.Fatal("old name still registered after rename")
	}
	if !newThere || live.Name != "renamed" || live.FullName != "admin/renamed" {
		t.Fatalf("new name not registered: %+v", live)
	}
	if reserved {
		t.Fatal("target reservation not released after rename")
	}
	select {
	case p := <-purged:
		if p != "admin/rename-lock" {
			t.Fatalf("purged prefix = %q, want the old name", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("old object prefix was not purged after the swap")
	}
	if raw, _ := st.Persist.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/renamed")); len(raw) != 0 {
		t.Fatal("rename intent was not cleared")
	}
}

func TestObjectStoreRenameReservesPrefixThroughCleanup(t *testing.T) {
	for _, copied := range []bool{true, false} {
		name := "aborted"
		staleName := "target"
		if copied {
			name = "published"
			staleName = "source"
		}
		t.Run(name, func(t *testing.T) {
			st := store.NewStore()
			st.SeedDefaultUser()
			admin := st.UsersByLogin["admin"]
			if st.CreateRepo(admin, "source", "", false) == nil {
				t.Fatal("create source")
			}
			st.RepoPrefixCopy = func(_, _ string) error {
				if !copied {
					return errors.New("copy failed")
				}
				return nil
			}
			purging := make(chan string, 1)
			finish := make(chan struct{})
			st.RepoPrefixDelete = func(prefix string) error {
				purging <- prefix
				<-finish
				return nil
			}
			done := make(chan bool, 1)
			go func() { done <- st.RenameRepo("admin", "source", "target") }()
			var prefix string
			select {
			case prefix = <-purging:
			case <-time.After(5 * time.Second):
				close(finish)
				t.Fatal("rename never reached cleanup")
			}
			premature := st.CreateRepo(admin, staleName, "", false)
			prematureCase := st.CreateRepo(admin, strings.ToUpper(staleName), "", false)
			close(finish)
			if success := <-done; success != copied {
				t.Fatalf("rename success = %v, want %v", success, copied)
			}
			if prefix != "admin/"+staleName || premature != nil || prematureCase != nil {
				t.Fatalf("cleanup of %s did not reserve both spellings of %s", prefix, staleName)
			}
			if st.CreateRepo(admin, staleName, "", false) == nil {
				t.Fatal("name not released after cleanup")
			}
		})
	}
}

func TestSharedRefreshAndRecoveryLeaveActiveRenameAlone(t *testing.T) {
	dir := t.TempDir()
	openPeer := func() *store.Store {
		persist := openTestPersistence(t, dir)
		persist.Dialect.Name = "dqlite"
		t.Cleanup(func() { _ = persist.Close() })
		st := store.NewStore()
		if err := st.SetPersistence(persist); err != nil {
			t.Fatal(err)
		}
		return st
	}
	first := openPeer()
	first.SeedDefaultUser()
	if first.CreateRepo(first.LookupUserByLogin("admin"), "source", "", false) == nil {
		t.Fatal("create source")
	}
	second := openPeer()
	copying := make(chan struct{})
	resume := make(chan struct{})
	first.RepoPrefixCopy = func(_, _ string) error {
		close(copying)
		<-resume
		return nil
	}
	first.RepoPrefixDelete = func(string) error { return nil }
	purgedByPeer := false
	second.RepoPrefixDelete = func(string) error {
		purgedByPeer = true
		return nil
	}
	result := make(chan bool, 1)
	go func() { result <- first.RenameRepo("admin", "source", "target") }()
	defer func() {
		close(resume)
		if !<-result {
			t.Error("rename did not commit")
		}
	}()
	select {
	case <-copying:
	case <-time.After(5 * time.Second):
		t.Fatal("rename never reached copy")
	}
	if err := second.RefreshFromPersistenceIfStale(); err != nil {
		t.Fatal(err)
	}
	if err := second.RetryRepositoryRecovery(); err != nil {
		t.Fatal(err)
	}
	if purgedByPeer {
		t.Fatal("peer purged a live rename")
	}
	raw, err := second.Persist.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/target"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("active rename intent after peer refresh = %q, %v", raw, err)
	}
	if second.CreateRepo(second.LookupUserByLogin("admin"), "target", "", false) != nil {
		t.Fatal("peer reused the reserved target")
	}
}

func TestLocalObjectStoreRenameRetriesInterruptedCleanup(t *testing.T) {
	st := store.NewStore()
	persist := openTestPersistence(t, t.TempDir())
	t.Cleanup(func() { _ = persist.Close() })
	if err := st.SetPersistence(persist); err != nil {
		t.Fatal(err)
	}
	st.SeedDefaultUser()
	admin := st.LookupUserByLogin("admin")
	if st.CreateRepo(admin, "source", "", false) == nil {
		t.Fatal("create source")
	}
	st.RepoPrefixCopy = func(_, _ string) error { return nil }
	var purges []string
	st.RepoPrefixDelete = func(prefix string) error {
		purges = append(purges, prefix)
		if len(purges) == 1 {
			return errors.New("object storage temporarily unavailable")
		}
		return nil
	}
	if !st.RenameRepo("admin", "source", "target") {
		t.Fatal("rename did not commit")
	}
	if err := st.RetryRepositoryRecovery(); err != nil {
		t.Fatal(err)
	}
	if len(purges) != 2 || purges[0] != "admin/source" || purges[1] != "admin/source" {
		t.Fatalf("purged prefixes = %v", purges)
	}
	if raw, err := persist.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/target")); err != nil || len(raw) != 0 {
		t.Fatalf("rename intent after recovery = %q, %v", raw, err)
	}
	if st.CreateRepo(admin, "source", "", false) == nil {
		t.Fatal("recovery did not release the source name")
	}
}

func TestObjectStoreTransferMovesBytesBeforePublishingOwner(t *testing.T) {
	st := store.NewStore()
	st.SeedDefaultUser()
	admin := st.LookupUserByLogin("admin")
	org := st.CreateOrg(admin, "destination", "Destination", "")
	if org == nil || st.CreateRepo(admin, "source", "", false) == nil {
		t.Fatal("create transfer fixture")
	}
	st.RepoPrefixCopy = func(from, to string) error {
		if from != "admin/source" || to != "destination/source" ||
			st.GetRepoByFullName(from) == nil || st.GetRepoByFullName(to) != nil {
			t.Errorf("unexpected copy state for %s to %s", from, to)
		}
		return nil
	}
	st.RepoPrefixDelete = func(prefix string) error {
		moved := st.GetRepoByFullName("destination/source")
		if prefix != "admin/source" || moved == nil || moved.OwnerID != org.ID || moved.OwnerType != "Organization" {
			t.Errorf("unexpected published state during cleanup of %s: %+v", prefix, moved)
		}
		return nil
	}
	if !st.TransferRepo("admin", "source", "destination") {
		t.Fatal("transfer failed")
	}
}

// TestInterruptedRepoRenameRecoveryPurgesUnpublishedPrefix proves recovery: an
// intent whose target never became live (crash mid-copy) has its partial new
// prefix purged and its intent cleared at startup.
func TestInterruptedRepoRenameRecoveryPurgesUnpublishedPrefix(t *testing.T) {
	dataDir := t.TempDir()
	p1 := openTestPersistence(t, dataDir)
	if err := p1.Put(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/newname"), store.PendingRename{
		From:      "admin/oldname",
		To:        "admin/newname",
		StartedAt: fixedTestTime,
	}); err != nil {
		t.Fatalf("record rename intent: %v", err)
	}
	if err := p1.Close(); err != nil {
		t.Fatalf("close first persistence: %v", err)
	}

	p2 := openTestPersistence(t, dataDir)
	defer func() { _ = p2.Close() }()
	st := store.NewStore()
	purged := make(chan string, 1)
	st.RepoPrefixDelete = func(fullName string) error {
		purged <- fullName
		return nil
	}
	if err := st.SetPersistence(p2); err != nil {
		t.Fatalf("resume rename: %v", err)
	}

	select {
	case p := <-purged:
		if p != "admin/newname" {
			t.Fatalf("recovery purged %q, want the unpublished new prefix admin/newname", p)
		}
	default:
		t.Fatal("recovery did not purge the leftover prefix")
	}
	if raw, _ := p2.Get(store.PendingRenamesBucket, store.PendingRepoRenameKey("admin/newname")); len(raw) != 0 {
		t.Fatal("rename intent was not cleared by recovery")
	}
}
