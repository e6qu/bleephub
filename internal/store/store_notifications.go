package store

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ThreadSubscription tracks a user's subscription to a notification thread.
type ThreadSubscription struct {
	Subscribed bool      `json:"subscribed"`
	Ignored    bool      `json:"ignored"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
}

// UserNotificationsState persists per-user notification read/subscription state.
type UserNotificationsState struct {
	LastReadAt         time.Time            `json:"last_read_at,omitempty"`
	RepoLastReadAt     map[string]time.Time `json:"repo_last_read_at,omitempty"`
	ReadThreadIDs      map[string]time.Time `json:"read_thread_ids,omitempty"`
	DismissedThreadIDs map[string]bool      `json:"dismissed_thread_ids,omitempty"`
	// SavedThreadIDs backs the web inbox's Saved view (not part of REST).
	SavedThreadIDs map[string]bool                `json:"saved_thread_ids,omitempty"`
	Subscriptions  map[string]*ThreadSubscription `json:"subscriptions,omitempty"`
}

// notificationThreadSource is the underlying resource a notification thread points at.
type notificationThreadSource struct {
	Type        string
	ID          int
	RepoID      int
	Number      int
	Title       string
	Body        string
	UpdatedAt   time.Time
	AuthorID    int
	AssigneeIDs []int
	// RequestedReviewerIDs: a requested reviewer gets a thread with reason
	// "review_requested" even without watching the repo.
	RequestedReviewerIDs []int
}

// NotificationThreadRow is one accepted thread source gathered under the read
// lock, carrying everything buildThread needs to render after the lock releases.
type NotificationThreadRow struct {
	src        notificationThreadSource
	Repo       *Repo `json:"-"`
	threadID   string
	reason     string
	unread     bool
	lastReadAt *time.Time
	saved      bool
}

func (row NotificationThreadRow) Saved() bool { return row.saved }

func (row NotificationThreadRow) UpdatedAt() time.Time { return row.src.UpdatedAt }

// BuildNotificationThreads renders rows into notification threads. Callers
// paginate rows first and this method shares repository JSON within the page.
func (st *Store) BuildNotificationThreads(rows []NotificationThreadRow, baseURL string) []*NotificationThread {
	threads := make([]*NotificationThread, len(rows))
	repositories := make(map[int]map[string]interface{})
	for i, row := range rows {
		repoJSON, ok := repositories[row.Repo.ID]
		if !ok {
			repoJSON = RepoToJSON(row.Repo, st, baseURL)
			repositories[row.Repo.ID] = repoJSON
		}
		threads[i] = st.buildThread(row, baseURL, repoJSON)
	}
	return threads
}

// NotificationRowsFor applies a request-credential reach check after the read
// lock releases. A nil predicate exposes no rows, so a caller cannot request a
// credential-blind view.
func (st *Store) NotificationRowsFor(user *User, opts NotificationListOptions, canRead func(*Repo) bool) []NotificationThreadRow {
	if canRead == nil {
		return nil
	}
	st.Mu.RLock()

	// A repo-scoped request (GET /repos/{o}/{r}/notifications) restricts the whole
	// pass to one repository's issues, PRs, and comments via the per-repo indexes,
	// so it does not walk every thread in the instance. The add closure still
	// filters by opts.RepoScope, so the result set is identical either way; an
	// unknown repo name yields nothing.
	scoped := false
	var scopedIssues map[int]*Issue
	var scopedPulls map[int]*PullRequest
	if opts.RepoScope != "" {
		if repo := st.RepoByNameLocked(opts.RepoScope); repo != nil {
			scoped = true
			scopedIssues = st.IssuesByRepo[repo.ID]
			scopedPulls = st.PullsByRepo[repo.ID]
		} else {
			st.Mu.RUnlock()
			return nil
		}
	}

	state := st.notificationsStateViewLocked(user.ID)
	preferences := notificationPreferencesLocked(st.Users[user.ID])
	var rows []NotificationThreadRow
	repoSnapshots := make(map[int]*Repo)

	// One pass over the candidate comments precomputes the (parentType, parentID)
	// sets the viewer commented on and was @-mentioned in, keeping the per-thread
	// reason O(1) instead of rescanning every comment per thread.
	commentedOn := make(map[notificationSubject]struct{})
	mentionedInComment := make(map[notificationSubject]struct{})
	addComment := func(c *Comment) {
		key := notificationSubject{strings.ToLower(c.ParentType), c.IssueID}
		if c.AuthorID == user.ID {
			commentedOn[key] = struct{}{}
		}
		if bodyMentions(c.Body, user.Login) {
			mentionedInComment[key] = struct{}{}
		}
	}
	if scoped {
		for _, issue := range scopedIssues {
			for _, c := range st.CommentsByParent[CommentCountKey("issue", issue.ID)] {
				addComment(c)
			}
		}
		for _, pr := range scopedPulls {
			for _, c := range st.CommentsByParent[CommentCountKey("pull_request", pr.ID)] {
				addComment(c)
			}
		}
	} else {
		for _, c := range st.Comments {
			addComment(c)
		}
	}

	add := func(src notificationThreadSource) {
		repo := st.Repos[src.RepoID]
		if repo == nil {
			return
		}
		if opts.RepoScope != "" && repo.FullName != opts.RepoScope {
			return
		}

		threadID := NotificationThreadID(src.Type, src.ID)
		// The inbox hides done threads; the Done view lists exactly those; the
		// Saved view lists the bookmark set regardless of done/read state.
		switch opts.View {
		case NotificationViewDone:
			if !state.DismissedThreadIDs[threadID] {
				return
			}
		case NotificationViewSaved:
			if !state.SavedThreadIDs[threadID] {
				return
			}
		default:
			done := state.DismissedThreadIDs[threadID]
			if (done && !opts.IncludeDone) || (opts.OnlyDone && !done) {
				return
			}
		}

		reason := notificationReasonWithComments(user, src, commentedOn, mentionedInComment)
		// Read access alone does not subscribe a user to a repo's issues and PRs;
		// a non-participant gets the thread only after subscribing or watching.
		// Saved/done membership already proves the thread was in the inbox, so
		// those views skip the subscription gate.
		if reason == "subscribed" && opts.View == "" && !state.DismissedThreadIDs[threadID] {
			threadSubscription := state.Subscriptions[threadID]
			repoSubscription := st.RepoSubscriptions[RepoSubscriptionKey(user.ID, repo.ID)]
			explicitlySubscribed := threadSubscription != nil && threadSubscription.Subscribed && !threadSubscription.Ignored
			watchingRepo := repoSubscription != nil && repoSubscription.Subscribed && !repoSubscription.Ignored
			if !explicitlySubscribed && !watchingRepo {
				return
			}
			// Watching notifies about activity from that point on; GitHub does
			// not backfill pre-existing issues/PRs. An explicit per-thread
			// subscribe still surfaces its own thread, and a zero CreatedAt
			// (records predating the stamp) stays inclusive.
			if !explicitlySubscribed && watchingRepo &&
				!repoSubscription.CreatedAt.IsZero() &&
				src.UpdatedAt.Before(repoSubscription.CreatedAt) {
				return
			}
		}
		if opts.Participating && reason == "subscribed" {
			return
		}
		// Notification preferences decide whether this thread class reaches the
		// web inbox (Settings → Notifications).
		if !preferences.NotificationDeliversWeb(src.Type, reason) {
			return
		}

		updated := src.UpdatedAt
		if !opts.Since.IsZero() && updated.Before(opts.Since) {
			return
		}
		if !opts.Before.IsZero() && updated.After(opts.Before) {
			return
		}

		// The effective last-read instant is the later of the global marker and
		// this thread's own repository marker. Marking a repository's
		// notifications read (PUT /repos/{o}/{r}/notifications, which records only
		// RepoLastReadAt[repo]) must clear those threads from the whole inbox, not
		// merely the repo-scoped listing — so consult the repo marker on every
		// view, keyed by the thread's own repo rather than only the requested
		// scope.
		lastRead := state.LastReadAt
		if r, ok := state.RepoLastReadAt[repo.FullName]; ok {
			if lastRead.IsZero() || r.After(lastRead) {
				lastRead = r
			}
		}
		unread := lastRead.IsZero() || updated.After(lastRead)
		if readAt, ok := state.ReadThreadIDs[threadID]; ok {
			if !updated.After(readAt) {
				unread = false
			}
		}
		// The unread filter applies only to the inbox; saved/done views list
		// their whole set.
		if opts.View == "" && !opts.All && !unread {
			return
		}

		snapshot := repoSnapshots[src.RepoID]
		if snapshot == nil {
			snapshot = cloneRepo(repo)
			repoSnapshots[src.RepoID] = snapshot
		}
		rows = append(rows, NotificationThreadRow{src, snapshot, threadID, reason, unread, lastReadAtFor(state, threadID), state.SavedThreadIDs[threadID]})
	}

	issuesToScan := st.Issues
	pullsToScan := st.PullRequests
	if scoped {
		issuesToScan = scopedIssues
		pullsToScan = scopedPulls
	}
	for _, issue := range issuesToScan {
		add(notificationThreadSource{
			Type:        "Issue",
			ID:          issue.ID,
			RepoID:      issue.RepoID,
			Number:      issue.Number,
			Title:       issue.Title,
			Body:        issue.Body,
			UpdatedAt:   issue.UpdatedAt,
			AuthorID:    issue.AuthorID,
			AssigneeIDs: issue.AssigneeIDs,
		})
	}
	for _, pr := range pullsToScan {
		add(notificationThreadSource{
			Type:                 "PullRequest",
			ID:                   pr.ID,
			RepoID:               pr.RepoID,
			Number:               pr.Number,
			Title:                pr.Title,
			Body:                 pr.Body,
			UpdatedAt:            pr.UpdatedAt,
			AuthorID:             pr.AuthorID,
			AssigneeIDs:          pr.AssigneeIDs,
			RequestedReviewerIDs: pr.RequestedReviewerIDs,
		})
	}

	st.Mu.RUnlock()

	// Access checks resolve credential and membership state under their own locks.
	// Every row in a repository has the same visibility for this request.
	readable := make(map[int]bool)
	rows = slices.DeleteFunc(rows, func(row NotificationThreadRow) bool {
		allowed, checked := readable[row.src.RepoID]
		if !checked {
			allowed = canRead(row.Repo)
			readable[row.src.RepoID] = allowed
		}
		return !allowed
	})
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].src.UpdatedAt.Equal(rows[j].src.UpdatedAt) {
			return rows[i].src.UpdatedAt.After(rows[j].src.UpdatedAt)
		}
		if rows[i].src.ID != rows[j].src.ID {
			return rows[i].src.ID > rows[j].src.ID
		}
		return rows[i].src.Type < rows[j].src.Type
	})

	return rows
}

// notificationReason derives the thread reason for a one-off lookup. Callers hold st.Mu.
func notificationReason(st *Store, user *User, src notificationThreadSource) string {
	if reason := notificationSubjectReason(user, src); reason != "" {
		return reason
	}
	reason := "subscribed"
	key := CommentCountKey(subjectParentType(src.Type), src.ID)
	for _, c := range st.CommentsByParent[key] {
		if bodyMentions(c.Body, user.Login) {
			return "mention"
		}
		if c.AuthorID == user.ID {
			reason = "comment"
		}
	}
	return reason
}

func notificationSubjectReason(user *User, src notificationThreadSource) string {
	if src.AuthorID == user.ID {
		return "author"
	}
	for _, aid := range src.AssigneeIDs {
		if aid == user.ID {
			return "assign"
		}
	}
	for _, rid := range src.RequestedReviewerIDs {
		if rid == user.ID {
			return "review_requested"
		}
	}
	if bodyMentions(src.Body, user.Login) {
		return "mention"
	}
	return ""
}

// subjectParentType maps a notification subject's Type ("Issue" / "PullRequest")
// to the ParentType spelling comment rows store ("issue" / "pull_request"). A
// PR's Type lower-cases to "pullrequest", which never equals a comment's
// "pull_request", so keying comment lookups on it silently dropped every PR
// comment/mention reason (and latest_comment_url).
func subjectParentType(subjectType string) string {
	if subjectType == "PullRequest" {
		return "pull_request"
	}
	return strings.ToLower(subjectType)
}

// bodyMentions reports whether body @-mentions login at a word boundary (so
// "@octocat" matches but "email@octocat.com" and "@octocatx" do not).
func bodyMentions(body, login string) bool {
	if login == "" || !strings.Contains(body, "@") {
		return false
	}
	lb, ll := strings.ToLower(body), strings.ToLower(login)
	needle := "@" + ll
	wordByte := func(b byte) bool {
		return b == '-' || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
	}
	for from := 0; ; {
		i := strings.Index(lb[from:], needle)
		if i < 0 {
			return false
		}
		pos := from + i
		okBefore := pos == 0 || !wordByte(lb[pos-1])
		after := pos + len(needle)
		okAfter := after >= len(lb) || !wordByte(lb[after])
		if okBefore && okAfter {
			return true
		}
		from = pos + 1
	}
}

type notificationSubject struct {
	parentType string
	id         int
}

// notificationReasonWithComments derives the thread reason from precomputed
// sets of commented-on subjects and mentions.
func notificationReasonWithComments(user *User, src notificationThreadSource, commentedOn, mentionedInComment map[notificationSubject]struct{}) string {
	if reason := notificationSubjectReason(user, src); reason != "" {
		return reason
	}
	key := notificationSubject{subjectParentType(src.Type), src.ID}
	if _, ok := mentionedInComment[key]; ok {
		return "mention"
	}
	if _, ok := commentedOn[key]; ok {
		return "comment"
	}
	return "subscribed"
}

func NotificationThreadID(sourceType string, sourceID int) string {
	switch strings.ToLower(sourceType) {
	case "issue":
		return "issue-" + strconv.Itoa(sourceID)
	case "pullrequest", "pull_request", "pull-request":
		return "pull-request-" + strconv.Itoa(sourceID)
	default:
		return fmt.Sprintf("%s-%d", strings.ToLower(sourceType), sourceID)
	}
}

func parseNotificationThreadID(threadID string) (string, int, bool) {
	switch {
	case strings.HasPrefix(threadID, "issue-"):
		id, err := strconv.Atoi(strings.TrimPrefix(threadID, "issue-"))
		return "Issue", id, err == nil
	case strings.HasPrefix(threadID, "pull-request-"):
		id, err := strconv.Atoi(strings.TrimPrefix(threadID, "pull-request-"))
		return "PullRequest", id, err == nil
	default:
		id, err := strconv.Atoi(threadID)
		if err == nil {
			return "", id, true
		}
		return "", 0, false
	}
}

// lastReadAtFor derives the thread's last-read timestamp. Callers hold st.Mu.
func lastReadAtFor(state *UserNotificationsState, threadID string) *time.Time {
	if readAt, ok := state.ReadThreadIDs[threadID]; ok {
		t := readAt
		return &t
	}
	if !state.LastReadAt.IsZero() {
		t := state.LastReadAt
		return &t
	}
	return nil
}

// buildThread renders one notification thread row. It takes the read lock to
// read the subject's comments.
func (st *Store) buildThread(row NotificationThreadRow, baseURL string, repoJSON map[string]interface{}) *NotificationThread {
	src, repo, threadID := row.src, row.Repo, row.threadID
	base := baseURL
	apiBase := baseURL + "/api/v3"
	var subjectURL, latestCommentURL, htmlURL string
	if src.Type == "Issue" {
		subjectURL = fmt.Sprintf("%s/api/v3/repos/%s/issues/%d", base, repo.FullName, src.Number)
		latestCommentURL = subjectURL + "/comments"
		htmlURL = fmt.Sprintf("%s/%s/issues/%d", base, repo.FullName, src.Number)
	} else {
		subjectURL = fmt.Sprintf("%s/api/v3/repos/%s/pulls/%d", base, repo.FullName, src.Number)
		latestCommentURL = fmt.Sprintf("%s/api/v3/repos/%s/issues/%d/comments", base, repo.FullName, src.Number)
		htmlURL = fmt.Sprintf("%s/%s/pull/%d", base, repo.FullName, src.Number)
	}

	// Point latest_comment_url at the most recent comment when one exists.
	var latestCommentID int
	var latestCommentAt time.Time
	st.Mu.RLock()
	key := CommentCountKey(subjectParentType(src.Type), src.ID)
	for _, c := range st.CommentsByParent[key] {
		if latestCommentID == 0 || c.CreatedAt.After(latestCommentAt) ||
			(c.CreatedAt.Equal(latestCommentAt) && c.ID > latestCommentID) {
			latestCommentID = c.ID
			latestCommentAt = c.CreatedAt
		}
	}
	st.Mu.RUnlock()
	if latestCommentID != 0 {
		latestCommentURL = fmt.Sprintf("%s/api/v3/repos/%s/issues/comments/%d", base, repo.FullName, latestCommentID)
	}

	return &NotificationThread{
		ID:               threadID,
		Repository:       repoJSON,
		SubjectTitle:     src.Title,
		SubjectURL:       subjectURL,
		SubjectType:      src.Type,
		LatestCommentURL: latestCommentURL,
		HTMLURL:          htmlURL,
		Reason:           row.reason,
		Unread:           row.unread,
		UpdatedAt:        src.UpdatedAt,
		LastReadAt:       row.lastReadAt,
		SubscriptionURL:  fmt.Sprintf("%s/notifications/threads/%s/subscription", apiBase, threadID),
		URL:              fmt.Sprintf("%s/notifications/threads/%s", apiBase, threadID),
	}
}

// GetNotificationThreadFor is the credential-aware form for HTTP handlers. The
// callback runs only after st.Mu is released; nil denies access.
func (st *Store) GetNotificationThreadFor(user *User, baseURL, threadID string, canRead func(*Repo) bool) *NotificationThread {
	if canRead == nil {
		return nil
	}
	sourceType, id, ok := parseNotificationThreadID(threadID)
	if !ok {
		return nil
	}

	var row *NotificationThreadRow
	st.Mu.RLock()
	if sourceType == "Issue" || sourceType == "" {
		if issue := st.Issues[id]; issue != nil {
			row = st.notificationIssueRowLocked(user, issue, NotificationThreadID("Issue", issue.ID))
		}
	}
	if row == nil && (sourceType == "PullRequest" || sourceType == "") {
		if pr := st.PullRequests[id]; pr != nil {
			row = st.notificationPullRequestRowLocked(user, pr, NotificationThreadID("PullRequest", pr.ID))
		}
	}
	st.Mu.RUnlock()

	if row == nil {
		return nil
	}
	if !canRead(row.Repo) {
		return nil
	}
	return st.buildThread(*row, baseURL, RepoToJSON(row.Repo, st, baseURL))
}

func (st *Store) notificationIssueRowLocked(user *User, issue *Issue, threadID string) *NotificationThreadRow {
	repo := st.Repos[issue.RepoID]
	if repo == nil {
		return nil
	}
	src := notificationThreadSource{
		Type:        "Issue",
		ID:          issue.ID,
		RepoID:      issue.RepoID,
		Number:      issue.Number,
		Title:       issue.Title,
		Body:        issue.Body,
		UpdatedAt:   issue.UpdatedAt,
		AuthorID:    issue.AuthorID,
		AssigneeIDs: issue.AssigneeIDs,
	}
	state := st.notificationsStateViewLocked(user.ID)
	return &NotificationThreadRow{src, cloneRepo(repo), threadID, notificationReason(st, user, src), true, lastReadAtFor(state, threadID), state.SavedThreadIDs[threadID]}
}

func (st *Store) notificationPullRequestRowLocked(user *User, pr *PullRequest, threadID string) *NotificationThreadRow {
	repo := st.Repos[pr.RepoID]
	if repo == nil {
		return nil
	}
	src := notificationThreadSource{
		Type:                 "PullRequest",
		ID:                   pr.ID,
		RepoID:               pr.RepoID,
		Number:               pr.Number,
		Title:                pr.Title,
		Body:                 pr.Body,
		UpdatedAt:            pr.UpdatedAt,
		AuthorID:             pr.AuthorID,
		AssigneeIDs:          pr.AssigneeIDs,
		RequestedReviewerIDs: pr.RequestedReviewerIDs,
	}
	state := st.notificationsStateViewLocked(user.ID)
	return &NotificationThreadRow{src, cloneRepo(repo), threadID, notificationReason(st, user, src), true, lastReadAtFor(state, threadID), state.SavedThreadIDs[threadID]}
}

// MarkNotificationsRead sets the global last-read timestamp for the user.
func (st *Store) MarkNotificationsRead(userID int, at time.Time, repoScope string) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	state := st.notificationsStateFor(userID)
	if repoScope != "" {
		if state.RepoLastReadAt == nil {
			state.RepoLastReadAt = map[string]time.Time{}
		}
		state.RepoLastReadAt[repoScope] = at
	} else {
		state.LastReadAt = at
	}
	st.persistNotificationsState(userID, state)
}

// MaxReadThreadIDs bounds the per-user read-marker set; PruneReadThreadSlack is
// the slack past the cap before a prune, amortising the O(n log n) prune to
// O(log n) per mark. Without the bound the map — re-serialised in full on every
// mark — grows unbounded (STORE-023).
const (
	MaxReadThreadIDs     = 50000
	PruneReadThreadSlack = 5000
)

// boundReadThreadIDs prunes the oldest read markers once the set grows a slack
// beyond the cap. Caller holds st.Mu for writing.
func boundReadThreadIDs(state *UserNotificationsState) {
	if len(state.ReadThreadIDs) <= MaxReadThreadIDs+PruneReadThreadSlack {
		return
	}
	type marker struct {
		Id string `json:"-"`
		at time.Time
	}
	markers := make([]marker, 0, len(state.ReadThreadIDs))
	for id, at := range state.ReadThreadIDs {
		markers = append(markers, marker{id, at})
	}
	sort.Slice(markers, func(i, j int) bool { return markers[i].at.Before(markers[j].at) })
	for i := 0; i < len(markers)-MaxReadThreadIDs; i++ {
		delete(state.ReadThreadIDs, markers[i].Id)
	}
}

// MarkThreadRead records a thread as read for the user.
func (st *Store) MarkThreadRead(userID int, threadID string, at time.Time) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	state := st.notificationsStateFor(userID)
	if state.ReadThreadIDs == nil {
		state.ReadThreadIDs = map[string]time.Time{}
	}
	state.ReadThreadIDs[threadID] = at
	boundReadThreadIDs(state)
	st.persistNotificationsState(userID, state)
}

// MarkThreadDone dismisses a thread. Done threads are retained (not deleted) so
// the Done view can list them.
func (st *Store) MarkThreadDone(userID int, threadID string) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	state := st.notificationsStateFor(userID)
	if state.DismissedThreadIDs == nil {
		state.DismissedThreadIDs = map[string]bool{}
	}
	state.DismissedThreadIDs[threadID] = true
	st.persistNotificationsState(userID, state)
}

// SetThreadSaved adds or removes a thread from the user's saved set.
func (st *Store) SetThreadSaved(userID int, threadID string, saved bool) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	state := st.notificationsStateFor(userID)
	if saved {
		state.SavedThreadIDs[threadID] = true
	} else {
		delete(state.SavedThreadIDs, threadID)
	}
	st.persistNotificationsState(userID, state)
}

// GetThreadSubscription returns the user's subscription for a thread.
func (st *Store) GetThreadSubscription(userID int, threadID string) *ThreadSubscription {
	st.Mu.RLock()
	defer st.Mu.RUnlock()
	state := st.notificationsStateViewLocked(userID)
	return state.Subscriptions[threadID]
}

// SetThreadSubscription sets or clears a thread subscription for the user.
func (st *Store) SetThreadSubscription(userID int, threadID string, sub *ThreadSubscription) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	state := st.notificationsStateFor(userID)
	if state.Subscriptions == nil {
		state.Subscriptions = map[string]*ThreadSubscription{}
	}
	if sub == nil {
		delete(state.Subscriptions, threadID)
	} else {
		state.Subscriptions[threadID] = sub
	}
	st.persistNotificationsState(userID, state)
}

// moveNotificationRepoKeyBatchLocked re-keys per-user notification read state
// from oldFull to newFull on a repo rename/transfer, staging into batch. Caller
// holds st.Mu.
func (st *Store) moveNotificationRepoKeyBatchLocked(batch *PersistBatch, oldFull, newFull string) {
	for userID, state := range st.NotificationsState {
		if state == nil || state.RepoLastReadAt == nil {
			continue
		}
		if at, ok := state.RepoLastReadAt[oldFull]; ok {
			state.RepoLastReadAt[newFull] = at
			delete(state.RepoLastReadAt, oldFull)
			batch.Put("notifications_state", strconv.Itoa(userID), state)
		}
	}
}

func (st *Store) deleteNotificationRepoKeyBatchLocked(batch *PersistBatch, fullName string) {
	for userID, state := range st.NotificationsState {
		if state == nil || state.RepoLastReadAt == nil {
			continue
		}
		if _, ok := state.RepoLastReadAt[fullName]; ok {
			delete(state.RepoLastReadAt, fullName)
			if batch != nil {
				batch.Put("notifications_state", strconv.Itoa(userID), state)
			} else {
				st.persistNotificationsState(userID, state)
			}
		}
	}
}

func (st *Store) deleteNotificationThreadStateBatchLocked(batch *PersistBatch, threadIDs []string) {
	if len(threadIDs) == 0 {
		return
	}
	for userID, state := range st.NotificationsState {
		if state == nil {
			continue
		}
		changed := false
		for _, threadID := range threadIDs {
			if state.ReadThreadIDs != nil {
				if _, ok := state.ReadThreadIDs[threadID]; ok {
					delete(state.ReadThreadIDs, threadID)
					changed = true
				}
			}
			if state.DismissedThreadIDs != nil {
				if _, ok := state.DismissedThreadIDs[threadID]; ok {
					delete(state.DismissedThreadIDs, threadID)
					changed = true
				}
			}
			if state.SavedThreadIDs != nil {
				if _, ok := state.SavedThreadIDs[threadID]; ok {
					delete(state.SavedThreadIDs, threadID)
					changed = true
				}
			}
			if state.Subscriptions != nil {
				if _, ok := state.Subscriptions[threadID]; ok {
					delete(state.Subscriptions, threadID)
					changed = true
				}
			}
		}
		if changed {
			if batch != nil {
				batch.Put("notifications_state", strconv.Itoa(userID), state)
			} else {
				st.persistNotificationsState(userID, state)
			}
		}
	}
}

// notificationsStateViewLocked returns the user's notification state for
// reading without mutating the store: a user with no recorded state gets a
// fresh zero-value view not inserted into the map. Callers hold st.Mu.
func (st *Store) notificationsStateViewLocked(userID int) *UserNotificationsState {
	if state, ok := st.NotificationsState[userID]; ok {
		return state
	}
	return &UserNotificationsState{}
}

// notificationsStateFor returns the user's notification state, lazily creating
// and normalizing it. Callers hold st.Mu for WRITING (it inserts and repairs
// nil inner maps).
func (st *Store) notificationsStateFor(userID int) *UserNotificationsState {
	if st.NotificationsState == nil {
		st.NotificationsState = map[int]*UserNotificationsState{}
	}
	state, ok := st.NotificationsState[userID]
	if !ok {
		state = &UserNotificationsState{
			RepoLastReadAt:     map[string]time.Time{},
			ReadThreadIDs:      map[string]time.Time{},
			DismissedThreadIDs: map[string]bool{},
			SavedThreadIDs:     map[string]bool{},
			Subscriptions:      map[string]*ThreadSubscription{},
		}
		st.NotificationsState[userID] = state
	}
	// Repair nil inner maps after loading from persistence.
	if state.RepoLastReadAt == nil {
		state.RepoLastReadAt = map[string]time.Time{}
	}
	if state.ReadThreadIDs == nil {
		state.ReadThreadIDs = map[string]time.Time{}
	}
	if state.DismissedThreadIDs == nil {
		state.DismissedThreadIDs = map[string]bool{}
	}
	if state.SavedThreadIDs == nil {
		state.SavedThreadIDs = map[string]bool{}
	}
	if state.Subscriptions == nil {
		state.Subscriptions = map[string]*ThreadSubscription{}
	}
	return state
}

func (st *Store) persistNotificationsState(userID int, state *UserNotificationsState) {
	if st.Persist != nil {
		st.Persist.MustPut("notifications_state", strconv.Itoa(userID), state)
	}
}

// NotificationThread is the wire-shape of a GitHub notification thread.
type NotificationThread struct {
	ID               string
	Repository       map[string]interface{}
	SubjectTitle     string
	SubjectURL       string
	SubjectType      string
	LatestCommentURL string
	HTMLURL          string
	Reason           string
	Unread           bool
	UpdatedAt        time.Time
	LastReadAt       *time.Time
	SubscriptionURL  string
	URL              string
}

// Web-only inbox views (/ui-data); the empty view is the normal inbox.
const (
	NotificationViewSaved = "saved"
	NotificationViewDone  = "done"
)

// NotificationListOptions controls filtering of ListNotifications.
type NotificationListOptions struct {
	All           bool
	Participating bool
	IncludeDone   bool
	OnlyDone      bool
	Since         time.Time
	Before        time.Time
	RepoScope     string
	// View selects a web-only inbox view; REST listings always use "".
	View string
}
