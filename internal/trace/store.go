package trace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

type Store struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	encoder *json.Encoder
}

func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("trace path is required")
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open trace store: %w", err)
	}

	return &Store{
		path:    path,
		file:    f,
		encoder: json.NewEncoder(f),
	}, nil
}

func (s *Store) Path() string {
	return s.path
}

func (s *Store) Append(event Event) error {
	if s == nil {
		return fmt.Errorf("trace store is nil")
	}

	normalized, err := normalizeEvent(event)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil || s.encoder == nil {
		return fmt.Errorf("trace store is closed")
	}

	if err := s.encoder.Encode(normalized); err != nil {
		return fmt.Errorf("append trace event: %w", err)
	}

	return nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil {
		return nil
	}

	err := s.file.Close()
	s.file = nil
	s.encoder = nil

	if err != nil {
		return fmt.Errorf("close trace store: %w", err)
	}

	return nil
}

type Reader struct {
	file   *os.File
	reader *bufio.Reader
}

func OpenReader(path string) (*Reader, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("trace path is required")
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open trace reader: %w", err)
	}

	return &Reader{
		file:   f,
		reader: bufio.NewReader(f),
	}, nil
}

func (r *Reader) Next() (Event, error) {
	if r == nil || r.reader == nil {
		return Event{}, io.EOF
	}

	for {
		line, err := r.reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return Event{}, fmt.Errorf("read trace line: %w", err)
		}

		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			if err == io.EOF {
				return Event{}, io.EOF
			}
			continue
		}

		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return Event{}, fmt.Errorf("decode trace line: %w", err)
		}

		if event.Payload == nil {
			event.Payload = map[string]any{}
		}

		return event, nil
	}
}

func (r *Reader) Close() error {
	if r == nil || r.file == nil {
		return nil
	}

	err := r.file.Close()
	r.file = nil
	r.reader = nil

	if err != nil {
		return fmt.Errorf("close trace reader: %w", err)
	}

	return nil
}

func ReadAll(path string) ([]Event, error) {
	reader, err := OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	events := make([]Event, 0)
	for {
		event, err := reader.Next()
		if err == io.EOF {
			return events, nil
		}
		if err != nil {
			return nil, err
		}

		events = append(events, event)
	}
}

func normalizeEvent(event Event) (Event, error) {
	if strings.TrimSpace(event.RunID) == "" {
		return Event{}, fmt.Errorf("event run_id is required")
	}
	if strings.TrimSpace(event.Type) == "" {
		return Event{}, fmt.Errorf("event type is required")
	}

	if event.TS.IsZero() {
		event.TS = time.Now().UTC()
	} else {
		event.TS = event.TS.UTC()
	}

	if event.Payload == nil {
		event.Payload = map[string]any{}
	}

	return event, nil
}
