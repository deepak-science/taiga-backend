package workouts

import (
	"bytes"
	"fmt"
	"io"
)

// MaxActivityFileBytes is the most ReadActivityFile reads of one file: config.MaxImportFileBytes, the largest file the repo can hold (uploads are capped lower, at app.max_upload_bytes). The upload and import paths enforce their own caps; this keeps a file from anywhere else, or a bug in those, from being read whole into memory.
const MaxActivityFileBytes = 64 << 20

// ReadActivityFile reads a FIT file, an Endomondo export's JSON or a TCX file, told apart by content rather than name. A file over MaxActivityFileBytes is ErrUnreadableFile.
func ReadActivityFile(r io.Reader) (*Run, error) {
	content, err := io.ReadAll(io.LimitReader(r, MaxActivityFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > MaxActivityFileBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrUnreadableFile, MaxActivityFileBytes)
	}
	// Every FIT header carries ".FIT" at bytes 8–11.
	if len(content) >= 12 && string(content[8:12]) == ".FIT" {
		return ReadFitFile(bytes.NewReader(content))
	}
	if trimmed := bytes.TrimSpace(content); len(trimmed) > 0 {
		switch trimmed[0] {
		case '[':
			return ReadEndomondoFile(bytes.NewReader(content))
		case '<':
			return ReadTCXFile(bytes.NewReader(content))
		}
	}
	return ReadFitFile(bytes.NewReader(content))
}
