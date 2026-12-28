package utility

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContainsPattern_U(t *testing.T) {
	testCases := []struct {
		name string
		in   string
		want sql.NullString
	}{
		{name: "empty text is no filter", in: "", want: sql.NullString{}},
		{name: "only whitespace is no filter", in: " \t\n ", want: sql.NullString{}},
		{name: "plain text is wrapped in wildcards", in: "egg", want: sql.NullString{String: "%egg%", Valid: true}},
		{name: "surrounding whitespace is trimmed, inner kept", in: "  boiled egg ", want: sql.NullString{String: "%boiled egg%", Valid: true}},
		{name: "a percent sign is matched literally", in: "50%", want: sql.NullString{String: `%50\%%`, Valid: true}},
		{name: "an underscore is matched literally", in: "a_b", want: sql.NullString{String: `%a\_b%`, Valid: true}},
		{name: "a backslash is matched literally", in: `C:\tmp`, want: sql.NullString{String: `%C:\\tmp%`, Valid: true}},
		{name: "a trailing backslash is matched literally, not escaping the closing wildcard", in: `dir\`, want: sql.NullString{String: `%dir\\%`, Valid: true}},
		{name: "an escaped wildcard stays literal, not re-escaped once", in: `\%`, want: sql.NullString{String: `%\\\%%`, Valid: true}},
		{name: "only wildcards are literal too", in: "%_%", want: sql.NullString{String: `%\%\_\%%`, Valid: true}},
		{name: "non-ASCII text is untouched", in: "café_ü", want: sql.NullString{String: `%café\_ü%`, Valid: true}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ContainsPattern(tc.in))
		})
	}
}
