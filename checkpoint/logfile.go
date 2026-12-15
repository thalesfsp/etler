package checkpoint

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"

	"github.com/thalesfsp/customerror/v2"
)

type logEntry struct {
	RunID  string `json:"runID"`
	Record Record `json:"record"`
}

// LogFile is an append-only JSONL Store implementing O(1) Save by appending one
// JSON line per record, replaying lines on Load (last record per key wins),
// and compacting via a temporary file on Delete.
type LogFile struct {
	mu   sync.Mutex
	path string
}

// NewLogFile returns an append-only JSONL checkpoint store backed by path.
func NewLogFile(path string) (*LogFile, error) {
	if path == "" {
		return nil, customerror.NewRequiredError("path")
	}

	return &LogFile{path: path}, nil
}

// Load replays the log file and returns runID's records (last record per key wins).
func (f *LogFile) Load(ctx context.Context, runID string) (map[string]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if !utf8.ValidString(runID) {
		return nil, customerror.NewInvalidError("runID: not valid UTF-8")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	records := map[string]Record{}

	err := f.replay(ctx, func(entry logEntry) {
		if entry.RunID == runID {
			records[entry.Record.Key] = entry.Record
		}
	})
	if err != nil {
		return nil, err
	}

	return records, nil
}

// Save appends record under runID as a single JSON line.
func (f *LogFile) Save(ctx context.Context, runID string, record Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !utf8.ValidString(runID) || !utf8.ValidString(record.Key) {
		return customerror.NewInvalidError("runID or key: not valid UTF-8")
	}

	line, err := json.Marshal(logEntry{RunID: runID, Record: record})
	if err != nil {
		return customerror.NewFailedToError("encode checkpoint log entry", customerror.WithError(err))
	}

	line = append(line, '\n')

	f.mu.Lock()
	defer f.mu.Unlock()

	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return customerror.NewFailedToError("open checkpoint log file", customerror.WithError(err))
	}

	_, writeErr := file.Write(line)
	closeErr := file.Close()

	if writeErr != nil {
		return customerror.NewFailedToError("write checkpoint log file", customerror.WithError(writeErr))
	}

	if closeErr != nil {
		return customerror.NewFailedToError("close checkpoint log file", customerror.WithError(closeErr))
	}

	return nil
}

// Delete removes all records for runID by compacting remaining runs through a
// temporary file and atomically renaming it into place.
func (f *LogFile) Delete(ctx context.Context, runID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !utf8.ValidString(runID) {
		return customerror.NewInvalidError("runID: not valid UTF-8")
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	found := false
	remaining := map[string]map[string]Record{}
	runOrder := []string{}
	keyOrder := map[string][]string{}

	err := f.replay(ctx, func(entry logEntry) {
		if entry.RunID == runID {
			found = true

			return
		}

		if remaining[entry.RunID] == nil {
			remaining[entry.RunID] = map[string]Record{}
			runOrder = append(runOrder, entry.RunID)
		}

		if _, exists := remaining[entry.RunID][entry.Record.Key]; !exists {
			keyOrder[entry.RunID] = append(keyOrder[entry.RunID], entry.Record.Key)
		}

		remaining[entry.RunID][entry.Record.Key] = entry.Record
	})
	if err != nil {
		return err
	}

	if !found {
		return nil
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*.tmp")
	if err != nil {
		return customerror.NewFailedToError("create temporary checkpoint log file", customerror.WithError(err))
	}

	tmpPath := tmpFile.Name()
	renamed := false

	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	writer := bufio.NewWriter(tmpFile)

	for _, rID := range runOrder {
		for _, key := range keyOrder[rID] {
			line, err := json.Marshal(logEntry{RunID: rID, Record: remaining[rID][key]})
			if err != nil {
				_ = tmpFile.Close()

				return customerror.NewFailedToError("encode checkpoint log entry", customerror.WithError(err))
			}

			if _, err := writer.Write(append(line, '\n')); err != nil {
				_ = tmpFile.Close()

				return customerror.NewFailedToError("write temporary checkpoint log file", customerror.WithError(err))
			}
		}
	}

	if err := writer.Flush(); err != nil {
		_ = tmpFile.Close()

		return customerror.NewFailedToError("flush temporary checkpoint log file", customerror.WithError(err))
	}

	if err := tmpFile.Close(); err != nil {
		return customerror.NewFailedToError("close temporary checkpoint log file", customerror.WithError(err))
	}

	if err := os.Rename(tmpPath, f.path); err != nil {
		return customerror.NewFailedToError("replace checkpoint log file", customerror.WithError(err))
	}

	renamed = true

	return nil
}

func (f *LogFile) replay(ctx context.Context, onEntry func(logEntry)) error {
	file, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return customerror.NewFailedToError("read checkpoint log file", customerror.WithError(err))
	}
	defer func() { _ = file.Close() }()

	reader := bufio.NewReader(file)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var entry logEntry
			if decodeErr := json.Unmarshal(trimmed, &entry); decodeErr != nil {
				return customerror.NewFailedToError("decode checkpoint log file", customerror.WithError(decodeErr))
			}

			onEntry(entry)
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return customerror.NewFailedToError("read checkpoint log file", customerror.WithError(err))
		}
	}

	return nil
}
