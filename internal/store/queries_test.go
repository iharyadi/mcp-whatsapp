package store

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return ts
}

func TestListMessages_ChatJIDFilter(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		ChatJID: "447700000001@s.whatsapp.net",
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("expected messages for Alice, got zero")
	}
	for _, m := range msgs {
		if m.ChatJID != "447700000001@s.whatsapp.net" {
			t.Fatalf("expected only Alice's chat, got ChatJID=%q", m.ChatJID)
		}
	}
	// Alice has 5 seeded messages.
	if got := len(msgs); got != 5 {
		t.Fatalf("expected 5 alice messages, got %d", got)
	}
}

func TestListMessages_AfterFilter(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	cutoff := mustTime(t, "2026-01-05 00:00:00")
	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		After: cutoff,
		Limit: 50,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("expected messages after cutoff")
	}
	for _, m := range msgs {
		if !m.Timestamp.After(cutoff) {
			t.Fatalf("message %q has timestamp %v, expected > %v", m.ID, m.Timestamp, cutoff)
		}
	}
}

// TestListMessages_AfterFilter_NonUTCStoredMessage covers the cross-timezone
// regression: whatsmeow events expose Local-zoned time.Time values, and the
// MCP After argument is RFC3339 UTC. The mattn/go-sqlite3 driver writes both
// with their original offset suffix, so SQLite ends up doing a lexicographic
// string compare across two different offsets. A message at 14:33-07:00
// (=21:33Z) ends up "less than" the cutoff 21:33+00:00 because '1' < '2', and
// the filter silently drops it.
func TestListMessages_AfterFilter_NonUTCStoredMessage(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	pdt := time.FixedZone("PDT", -7*3600)
	stored := time.Date(2026, 5, 5, 14, 33, 37, 0, pdt) // 21:33:37Z
	cutoff := time.Date(2026, 5, 5, 21, 33, 0, 0, time.UTC)
	if !stored.After(cutoff) {
		t.Fatalf("test setup wrong: stored %v not strictly after cutoff %v", stored, cutoff)
	}

	m := Message{
		ID:        "tz1",
		ChatJID:   "447700000001@s.whatsapp.net",
		Sender:    "447700000001@s.whatsapp.net",
		Content:   "after a tz-shifted store",
		Timestamp: stored,
	}
	if err := s.StoreMessage(ctx, m, nil, nil, nil, 0); err != nil {
		t.Fatalf("StoreMessage: %v", err)
	}

	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		ChatJID: "447700000001@s.whatsapp.net",
		After:   cutoff,
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}

	var found bool
	for _, msg := range msgs {
		if msg.ID == "tz1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected message tz1 in results, got %d messages without it", len(msgs))
	}
}

func TestListMessages_QueryCaseInsensitive(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Seed has content "HOW are you" in uppercase.
	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		Query: "how are",
		Limit: 50,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 match for 'how are', got %d", len(msgs))
	}
	if msgs[0].ID != "a3" {
		t.Fatalf("expected match on message a3, got %q", msgs[0].ID)
	}
}

func TestListMessages_Pagination(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	page0, err := s.ListMessages(ctx, ListMessagesParams{Limit: 2, Page: 0})
	if err != nil {
		t.Fatalf("ListMessages page 0: %v", err)
	}
	if len(page0) != 2 {
		t.Fatalf("page 0 should return 2, got %d", len(page0))
	}
	page1, err := s.ListMessages(ctx, ListMessagesParams{Limit: 2, Page: 1})
	if err != nil {
		t.Fatalf("ListMessages page 1: %v", err)
	}
	if len(page1) != 2 {
		t.Fatalf("page 1 should return 2, got %d", len(page1))
	}

	// Pages must not overlap.
	seen := map[string]bool{}
	for _, m := range page0 {
		seen[m.ID] = true
	}
	for _, m := range page1 {
		if seen[m.ID] {
			t.Fatalf("message %q appears on both pages", m.ID)
		}
	}

	// Ordering: both pages should be DESC timestamp, and all page0 timestamps
	// should be >= all page1 timestamps.
	for _, a := range page0 {
		for _, b := range page1 {
			if a.Timestamp.Before(b.Timestamp) {
				t.Fatalf("page0 msg %v before page1 msg %v", a.Timestamp, b.Timestamp)
			}
		}
	}
}

func TestListChats_SortByLastActive(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// NOTE: ListChats always selects latest_msg.* columns even when
	// includeLastMessage=false, which causes a SQL error. Until the source
	// is fixed, tests pass true here. See bug note in the test summary.
	chats, err := s.ListChats(ctx, "", 20, 0, true, "last_active")
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	// Seed has 4 chats: Alice (direct), Project Team (group), Bob (direct),
	// LidOnly (@lid). ListChats does not filter @lid.
	if len(chats) != 4 {
		t.Fatalf("expected 4 chats, got %d", len(chats))
	}
	for i := 1; i < len(chats); i++ {
		if chats[i-1].LastMessageTime.Before(chats[i].LastMessageTime) {
			t.Fatalf("chats not sorted DESC by last_message_time: %v then %v",
				chats[i-1].LastMessageTime, chats[i].LastMessageTime)
		}
	}
	// Most recent should be Project Team (2026-01-10).
	if chats[0].JID != "123456789@g.us" {
		t.Fatalf("expected Project Team first, got %q", chats[0].JID)
	}
}

func TestListChats_SortByName(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// See note in TestListChats_SortByLastActive.
	chats, err := s.ListChats(ctx, "", 20, 0, true, "name")
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	names := make([]string, len(chats))
	for i, c := range chats {
		names[i] = c.Name
	}
	if !sort.StringsAreSorted(names) {
		t.Fatalf("chats not sorted ascending by name: %v", names)
	}
}

func TestListChats_IncludeLastMessage(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	chats, err := s.ListChats(ctx, "", 20, 0, true, "last_active")
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(chats) == 0 {
		t.Fatal("no chats returned")
	}
	// At least one chat should now have a non-empty last message.
	anyNonEmpty := false
	for _, c := range chats {
		if c.LastMessage != "" {
			anyNonEmpty = true
			break
		}
	}
	if !anyNonEmpty {
		t.Fatal("expected at least one LastMessage populated when includeLastMessage=true")
	}
}

func TestSearchContacts_ExcludesGroups(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Empty query returns all non-group chats.
	contacts, err := s.SearchContacts(ctx, "")
	if err != nil {
		t.Fatalf("SearchContacts: %v", err)
	}
	for _, c := range contacts {
		if c.JID == "123456789@g.us" {
			t.Fatalf("SearchContacts returned a group: %+v", c)
		}
	}
	if len(contacts) != 2 {
		t.Fatalf("expected 2 contacts (Alice + Bob), got %d", len(contacts))
	}

	// Filtering by name.
	got, err := s.SearchContacts(ctx, "Alice")
	if err != nil {
		t.Fatalf("SearchContacts Alice: %v", err)
	}
	if len(got) != 1 || got[0].Name != "Alice" {
		t.Fatalf("expected one match for Alice, got %+v", got)
	}
}

func TestGetChat(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// NOTE: Same shape as ListChats — GetChat references m.* columns even
	// when includeLastMessage=false, causing a SQL error. Tests pass true.
	c, err := s.GetChat(ctx, "447700000001@s.whatsapp.net", true)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if c == nil {
		t.Fatal("expected chat, got nil")
	}
	if c.Name != "Alice" {
		t.Fatalf("expected Alice, got %q", c.Name)
	}

	missing, err := s.GetChat(ctx, "999@s.whatsapp.net", true)
	if err != nil {
		t.Fatalf("GetChat unknown: %v", err)
	}
	if missing != nil {
		t.Fatalf("expected nil for unknown chat, got %+v", missing)
	}
}

func TestGetMessageContext(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// a3 is the middle-ish Alice message (2026-01-03). Ask for 2 before, 1 after.
	c, err := s.GetMessageContext(ctx, "a3", 2, 1)
	if err != nil {
		t.Fatalf("GetMessageContext: %v", err)
	}
	if c.Message.ID != "a3" {
		t.Fatalf("expected target a3, got %q", c.Message.ID)
	}
	if len(c.Before) != 2 {
		t.Fatalf("expected 2 before, got %d", len(c.Before))
	}
	if len(c.After) != 1 {
		t.Fatalf("expected 1 after, got %d", len(c.After))
	}
	// All context messages are from Alice's chat.
	for _, m := range append(append([]Message{}, c.Before...), c.After...) {
		if m.ChatJID != "447700000001@s.whatsapp.net" {
			t.Fatalf("context message from wrong chat: %+v", m)
		}
	}
}

func TestGetSenderName(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	got := s.GetSenderName(ctx, "447700000001@s.whatsapp.net")
	if got != "Alice" {
		t.Fatalf("expected Alice, got %q", got)
	}
}

func TestListChats_IsGroupField(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	chats, err := s.ListChats(ctx, "", 20, 0, true, "last_active")
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}

	var sawGroup, sawDirect bool
	for _, c := range chats {
		switch c.JID {
		case "123456789@g.us":
			sawGroup = true
			if !c.IsGroup {
				t.Fatalf("chat %q should have IsGroup=true", c.JID)
			}
		case "447700000001@s.whatsapp.net":
			sawDirect = true
			if c.IsGroup {
				t.Fatalf("chat %q should have IsGroup=false", c.JID)
			}
		}
	}
	if !sawGroup {
		t.Fatal("expected to see the @g.us chat in list")
	}
	if !sawDirect {
		t.Fatal("expected to see a direct chat in list")
	}
}

func TestListMessages_IsGroupField(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// g1 lives in the Project Team group; a1 lives in a direct chat.
	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		ChatJID: "123456789@g.us",
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("ListMessages group: %v", err)
	}
	if len(msgs) == 0 {
		t.Fatal("expected group messages")
	}
	for _, m := range msgs {
		if !m.IsGroup {
			t.Fatalf("group message %q should have IsGroup=true", m.ID)
		}
	}

	direct, err := s.ListMessages(ctx, ListMessagesParams{
		ChatJID: "447700000001@s.whatsapp.net",
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("ListMessages direct: %v", err)
	}
	if len(direct) == 0 {
		t.Fatal("expected direct messages")
	}
	for _, m := range direct {
		if m.IsGroup {
			t.Fatalf("direct message %q should have IsGroup=false", m.ID)
		}
	}
}

func TestSearchContacts_ExcludesLID(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	contacts, err := s.SearchContacts(ctx, "")
	if err != nil {
		t.Fatalf("SearchContacts: %v", err)
	}
	for _, c := range contacts {
		if strings.HasSuffix(c.JID, "@lid") {
			t.Fatalf("SearchContacts returned an @lid row: %+v", c)
		}
	}

	// Searching by the LID-only name must also return nothing.
	got, err := s.SearchContacts(ctx, "LidOnly")
	if err != nil {
		t.Fatalf("SearchContacts LidOnly: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected zero results for LidOnly query, got %+v", got)
	}
}

func TestGetNewestMessage(t *testing.T) {
	s := openTestStore(t)

	id, ts, isFromMe, err := s.GetNewestMessage("447700000001@s.whatsapp.net")
	if err != nil {
		t.Fatalf("GetNewestMessage: %v", err)
	}
	if id != "a5" {
		t.Fatalf("expected newest alice msg id a5, got %q", id)
	}
	if !ts.Equal(mustTime(t, "2026-01-09 10:00:00")) {
		t.Fatalf("unexpected timestamp: %v", ts)
	}
	if isFromMe {
		t.Fatalf("expected is_from_me=false, got true")
	}
}

// TestMigrateLegacyTimezones_RewritesNonUTCRows covers existing messages.db
// files that were written by previous versions of the server in non-UTC
// timezones. The legacy rows carry e.g. `-07:00` offsets, which do not
// lexicographically compare against new `+00:00`-suffixed inserts or against
// UTC RFC3339 query arguments. The migration must normalize them.
func TestMigrateLegacyTimezones_RewritesNonUTCRows(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Bypass StoreMessage so we insert the literal pre-fix string a previous
	// server version would have written.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO messages
		   (id, chat_jid, sender, content, timestamp, is_from_me)
		 VALUES
		   (?, ?, ?, ?, ?, ?)`,
		"legacy1", "447700000001@s.whatsapp.net",
		"447700000001@s.whatsapp.net", "from PDT box",
		"2026-05-05 14:33:37-07:00", false,
	)
	if err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	_, err = s.db.ExecContext(ctx,
		"UPDATE chats SET last_message_time = ? WHERE jid = ?",
		"2026-05-05 14:33:37-07:00", "447700000001@s.whatsapp.net",
	)
	if err != nil {
		t.Fatalf("seed legacy chat row: %v", err)
	}

	if err := migrateLegacyTimezones(s.db); err != nil {
		t.Fatalf("migrateLegacyTimezones: %v", err)
	}

	var got string
	if err := s.db.QueryRow(
		"SELECT CAST(timestamp AS TEXT) FROM messages WHERE id = 'legacy1'",
	).Scan(&got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.HasSuffix(got, "+00:00") {
		t.Fatalf("expected migrated row to end with +00:00, got %q", got)
	}
	if !strings.HasPrefix(got, "2026-05-05 21:33:37") {
		t.Fatalf("expected migrated row to start with the UTC instant 21:33:37, got %q", got)
	}

	var chatGot string
	if err := s.db.QueryRow(
		"SELECT CAST(last_message_time AS TEXT) FROM chats WHERE jid = ?",
		"447700000001@s.whatsapp.net",
	).Scan(&chatGot); err != nil {
		t.Fatalf("read back chat: %v", err)
	}
	if !strings.HasSuffix(chatGot, "+00:00") {
		t.Fatalf("expected migrated chat row to end with +00:00, got %q", chatGot)
	}

	cutoff := time.Date(2026, 5, 5, 21, 33, 0, 0, time.UTC)
	msgs, err := s.ListMessages(ctx, ListMessagesParams{
		ChatJID: "447700000001@s.whatsapp.net",
		After:   cutoff,
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var found bool
	for _, m := range msgs {
		if m.ID == "legacy1" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected migrated row legacy1 to be returned, got %d rows without it", len(msgs))
	}
}

// TestMigrateLegacyTimezones_Idempotent ensures running the migration twice
// doesn't double-format already-UTC rows or otherwise corrupt them.
func TestMigrateLegacyTimezones_Idempotent(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	m := Message{
		ID: "ok1", ChatJID: "447700000001@s.whatsapp.net",
		Sender: "x", Content: "post-fix row",
		Timestamp: time.Date(2026, 5, 5, 21, 33, 37, 0, time.UTC),
	}
	if err := s.StoreMessage(ctx, m, nil, nil, nil, 0); err != nil {
		t.Fatalf("StoreMessage: %v", err)
	}

	var before string
	if err := s.db.QueryRow(
		"SELECT CAST(timestamp AS TEXT) FROM messages WHERE id = 'ok1'",
	).Scan(&before); err != nil {
		t.Fatalf("pre-migration scan: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := migrateLegacyTimezones(s.db); err != nil {
			t.Fatalf("migrateLegacyTimezones run %d: %v", i, err)
		}
	}

	var after string
	if err := s.db.QueryRow(
		"SELECT CAST(timestamp AS TEXT) FROM messages WHERE id = 'ok1'",
	).Scan(&after); err != nil {
		t.Fatalf("post-migration scan: %v", err)
	}
	if before != after {
		t.Fatalf("idempotent migration changed already-UTC row: before=%q after=%q", before, after)
	}
}
