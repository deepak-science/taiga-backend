package models

import (
	"context"
	"errors"
	"log"

	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

// ParseFailure is why a file couldn't be made into a workout, as one of a few fixed codes: never the error's text, which can quote the file.
type ParseFailure string

const (
	// ParseUnreadable: not a FIT, TCX or Endomondo JSON file that decodes.
	ParseUnreadable ParseFailure = "unreadable"
	// ParseMultiSession: a FIT file with more than one session (a multi-sport activity).
	ParseMultiSession ParseFailure = "multi_session"
	// ParseUnsupported: decodes, but isn't an activity taiga reads, such as one with no session or lap.
	ParseUnsupported ParseFailure = "unsupported"
	// ParseOther: no content to read.
	ParseOther ParseFailure = "other"
	// ParseUnknown is what the admin counts call a file with no workout and no reason: it failed before reasons were kept, or its workout was deleted.
	ParseUnknown ParseFailure = "unknown"
)

// parseFailureOf is the code for an error that reading the file would hit again, or false for one that might pass on a retry.
func parseFailureOf(err error) (ParseFailure, bool) {
	switch {
	// Before ErrUnsupportedActivity, which it also is.
	case errors.Is(err, workouts.ErrMultiSession):
		return ParseMultiSession, true
	case errors.Is(err, workouts.ErrUnsupportedActivity):
		return ParseUnsupported, true
	case errors.Is(err, workouts.ErrUnreadableFile):
		return ParseUnreadable, true
	case errors.Is(err, ErrNoFileContent):
		return ParseOther, true
	}
	return "", false
}

// noteParseFailure records why the file failed to read, when it's a reason that will hold; the caller's error is what matters, so a failure to record is only logged.
func (m *storeModel) noteParseFailure(ctx context.Context, activityFileID int32, readErr error, userToken *tokens.UserToken) {
	reason, ok := parseFailureOf(readErr)
	if !ok {
		return
	}
	q, err := m.store.GetQuerier()
	if err == nil {
		r := string(reason)
		err = q.SetActivityFileParseFailure(ctx, &db.SetActivityFileParseFailureParams{ID: activityFileID, UserID: &userToken.ID, ParseFailure: &r})
	}
	if err != nil {
		log.Printf("Could not record why activity file %d failed to parse: %v", activityFileID, err)
	}
}

func clearParseFailure(ctx context.Context, q db.Querier, activityFileID int32, userToken *tokens.UserToken) error {
	return q.SetActivityFileParseFailure(ctx, &db.SetActivityFileParseFailureParams{ID: activityFileID, UserID: &userToken.ID})
}
