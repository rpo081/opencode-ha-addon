package addon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const stateVersion = 1

// ServerInfo is the public part of the upstream /api/info response.
type ServerInfo struct {
	Version  string   `json:"version"`
	Hostname string   `json:"hostname,omitempty"`
	URLs     []string `json:"urls,omitempty"`
}

// Connection is everything the add-on knows about its single paired server.
// Secret is either a pairing session token or the server password and must
// never be serialized into API responses or logs.
type Connection struct {
	Generation   uint64     `json:"generation"`
	BaseURL      string     `json:"base_url"`
	AuthMode     string     `json:"auth_mode"`
	Secret       string     `json:"secret"`
	Server       ServerInfo `json:"server"`
	PairedAt     time.Time  `json:"paired_at"`
	NeedsRepair  bool       `json:"needs_repair,omitempty"`
	RepairReason string     `json:"repair_reason,omitempty"`
}

func (c *Connection) clone() *Connection {
	if c == nil {
		return nil
	}
	out := *c
	out.Server.URLs = append([]string(nil), c.Server.URLs...)
	return &out
}

type persistedState struct {
	Version    int         `json:"version"`
	Connection *Connection `json:"connection,omitempty"`
}

// Store keeps the connection state in memory and persists it atomically to
// /data/state.json with owner-only permissions.
type Store struct {
	mu             sync.RWMutex
	path           string
	state          persistedState
	lastGeneration uint64
}

// NewStore loads the state file if it exists. A corrupt state file is an error
// rather than being silently discarded, so credentials are never lost without
// the administrator noticing.
func NewStore(path string) (*Store, error) {
	s := &Store{path: path, state: persistedState{Version: stateVersion}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if st.Version != 0 && st.Version != stateVersion {
		return nil, fmt.Errorf("unsupported state version %d in %s", st.Version, path)
	}
	st.Version = stateVersion
	if st.Connection != nil {
		if st.Connection.BaseURL == "" || st.Connection.Secret == "" || st.Connection.Generation == 0 {
			return nil, fmt.Errorf("state file %s is incomplete; remove it and pair again", path)
		}
		s.lastGeneration = st.Connection.Generation
	}
	s.state = st
	return s, nil
}

// Snapshot returns a deep copy of the current connection, or nil if unpaired.
func (s *Store) Snapshot() *Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Connection.clone()
}

// SetConnection stores a freshly verified connection and returns its copy.
func (s *Store) SetConnection(baseURL, authMode, secret string, info ServerInfo, now time.Time) (*Connection, error) {
	if baseURL == "" || secret == "" || (authMode != "pair" && authMode != "password") {
		return nil, errors.New("invalid connection")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// A strictly increasing generation distinguishes this connection from
	// every earlier one, so late responses from an old pairing cannot mark a
	// new connection as broken.
	generation := uint64(now.UnixNano())
	if generation <= s.lastGeneration {
		generation = s.lastGeneration + 1
	}
	conn := &Connection{
		Generation: generation,
		BaseURL:    baseURL,
		AuthMode:   authMode,
		Secret:     secret,
		Server:     info,
		PairedAt:   now.UTC(),
	}
	next := persistedState{Version: stateVersion, Connection: conn}
	if err := writeStateFile(s.path, next); err != nil {
		return nil, err
	}
	s.state = next
	s.lastGeneration = generation
	return conn.clone(), nil
}

// Clear forgets the stored connection.
func (s *Store) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove state: %w", err)
	}
	s.state = persistedState{Version: stateVersion}
	return nil
}

// MarkRepair flags the connection as rejected by the upstream server, but only
// if generation still identifies the current connection.
func (s *Store) MarkRepair(generation uint64, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	conn := s.state.Connection
	if conn == nil || conn.Generation != generation || conn.NeedsRepair {
		return false, nil
	}
	next := persistedState{Version: stateVersion, Connection: conn.clone()}
	next.Connection.NeedsRepair = true
	next.Connection.RepairReason = reason
	if err := writeStateFile(s.path, next); err != nil {
		return false, err
	}
	s.state = next
	return true, nil
}

func writeStateFile(path string, st persistedState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, ".state-*.json")
	if err != nil {
		return fmt.Errorf("create temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("protect temporary state file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return fmt.Errorf("write state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace state: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
