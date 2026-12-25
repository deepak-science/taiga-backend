package workouts_test

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

// zeros is an endless stream of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ReadActivityFile stops reading at its limit, so an endless or oversize input is turned away instead of filling memory.
func TestReadActivityFileLimit(t *testing.T) {
	assert.EqualValues(t, config.MaxImportFileBytes, workouts.MaxActivityFileBytes, "the reader takes any file an import can store")

	_, err := workouts.ReadActivityFile(zeros{})
	assert.ErrorIs(t, err, workouts.ErrUnreadableFile, "an endless input")

	fit := testsupport.EncodeFIT(t, time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC), []testsupport.Split{{Meters: 1000, Seconds: 300}})
	padded := io.MultiReader(bytes.NewReader(fit), io.LimitReader(zeros{}, workouts.MaxActivityFileBytes))
	_, err = workouts.ReadActivityFile(padded)
	assert.ErrorIs(t, err, workouts.ErrUnreadableFile, "a real file padded past the limit")

	run, err := workouts.ReadActivityFile(bytes.NewReader(fit))
	require.NoError(t, err)
	assert.Equal(t, time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC), run.Summary.StartTime)
}
