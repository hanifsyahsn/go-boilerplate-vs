package list

import (
	"context"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/pagination"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

func TestService_List_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name       string
		req        Request
		extra      []string // more of the caller's notes (titles), seeded after the four below
		wantTitles []string
		wantTotal  int64
	}{
		{name: "only the caller's live notes, newest first", req: Request{Sort: "-created_at"}, wantTitles: []string{"Ideas", "Groceries list"}, wantTotal: 2},
		{name: "oldest first", req: Request{Sort: "created_at"}, wantTitles: []string{"Groceries list", "Ideas"}, wantTotal: 2},
		{name: "by title", req: Request{Sort: "title"}, wantTitles: []string{"Groceries list", "Ideas"}, wantTotal: 2},
		{name: "by title, descending", req: Request{Sort: "-title"}, wantTitles: []string{"Ideas", "Groceries list"}, wantTotal: 2},
		{name: "search matches title or body, ignoring case", req: Request{Q: "MILK", Sort: "-created_at"}, wantTitles: []string{"Groceries list"}, wantTotal: 1},
		// filter[q] is a literal substring (decision 0034): LIKE's wildcards and escape in it match only themselves.
		{name: "a percent sign in the search matches only a percent sign", req: Request{Q: "50%", Sort: "title"},
			extra: []string{"Sale 50% off", "Sale 500 g"}, wantTitles: []string{"Sale 50% off"}, wantTotal: 1},
		{name: "a search of only a percent sign is not a match-all", req: Request{Q: "%", Sort: "title"},
			extra: []string{"Sale 50% off"}, wantTitles: []string{"Sale 50% off"}, wantTotal: 1},
		{name: "an underscore in the search matches only an underscore", req: Request{Q: "a_b", Sort: "title"},
			extra: []string{"a_b plan", "axb plan"}, wantTitles: []string{"a_b plan"}, wantTotal: 1},
		{name: "a backslash in the search matches only a backslash", req: Request{Q: `C:\tmp`, Sort: "title"},
			extra: []string{`Path C:\tmp`, "Path C:tmp"}, wantTitles: []string{`Path C:\tmp`}, wantTotal: 1},
		{name: "a trailing backslash in the search matches only a backslash", req: Request{Q: `dir\`, Sort: "title"},
			extra: []string{`Back dir\`, "Back dir%"}, wantTitles: []string{`Back dir\`}, wantTotal: 1},
		{name: "page 2 of size 1", req: Request{Sort: "-created_at", Request: pagination.Request{Page: 2, PageSize: 1}}, wantTitles: []string{"Groceries list"}, wantTotal: 2},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			me := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
			other := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})

			testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: "Groceries list", Body: "milk", CreatedBy: me})
			testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: "Ideas", CreatedBy: me})
			testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: "Deleted", CreatedBy: me, Deleted: true})
			testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: "Someone else's milk", CreatedBy: other})
			for _, title := range tc.extra {
				testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: title, CreatedBy: me})
			}

			notes, meta, err := NewService(sqlc.New(testDB)).List(context.Background(), tc.req, me)
			require.NoError(t, err)

			titles := make([]string, 0, len(notes))
			for _, n := range notes {
				titles = append(titles, n.Title)
			}
			require.Equal(t, tc.wantTitles, titles)
			require.Equal(t, tc.wantTotal, meta.Total)
		})
	}
}
