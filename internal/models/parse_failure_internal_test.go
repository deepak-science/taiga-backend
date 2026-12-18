package models

import (
	"fmt"
	"io"
	"testing"

	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

func TestParseFailureOf(t *testing.T) {
	readErr := func(sessions int) error {
		a := filedef.NewActivity()
		for range sessions {
			a.Sessions = append(a.Sessions, mesgdef.NewSession(nil))
		}
		_, err := workouts.ReadActivity(a)
		require.Error(t, err)
		return err
	}

	for name, tc := range map[string]struct {
		err  error
		want ParseFailure
		ok   bool
	}{
		"no session":        {readErr(0), ParseUnsupported, true},
		"no lap":            {fmt.Errorf("%w: the file has no lap", workouts.ErrUnsupportedActivity), ParseUnsupported, true},
		"multi-session":     {readErr(3), ParseMultiSession, true},
		"wrapped multi":     {fmt.Errorf("reading: %w", readErr(2)), ParseMultiSession, true},
		"unreadable":        {fmt.Errorf("%w: bad header", workouts.ErrUnreadableFile), ParseUnreadable, true},
		"no content":        {ErrNoFileContent, ParseOther, true},
		"transient":         {io.ErrUnexpectedEOF, "", false},
		"wrapped transient": {fmt.Errorf("fetching: %w", io.ErrUnexpectedEOF), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := parseFailureOf(tc.err)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
