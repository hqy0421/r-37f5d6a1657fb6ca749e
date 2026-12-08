package crosscheck

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"languagerelay/internal/archive"
)

var (
	// ErrNotFound means no saved material has the requested id.
	ErrNotFound = errors.New("cross-check material does not exist")
	// ErrCapacity bounds the number of frozen sheets in one data directory.
	ErrCapacity = errors.New("cross-check archive is full")
)

const maxMaterials = 500

var materialID = regexp.MustCompile(`^cc-[0-9a-f]{24}$`)

// Store persists frozen cross-check sheets as individual JSON documents under
// one data directory. Sheets are write-once: Create always mints a new id and
// there is no update path, so a later supplement to either recorder archive
// can never overwrite an earlier comparison.
type Store struct {
	dir string
	mu  sync.RWMutex
}

// Open opens (and creates) the cross-check directory.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("open cross-check archive: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Summary is the list-view projection of a saved sheet.
type Summary struct {
	ID        string   `json:"id"`
	CreatedAt string   `json:"created_at"`
	Title     string   `json:"title,omitempty"`
	ElapsedMS int64    `json:"elapsed_ms"`
	A         Ref      `json:"a"`
	B         Ref      `json:"b"`
	Targets   []string `json:"targets"`
}

// Create builds the sheet from the current snapshots, freezes it with a fresh
// id and timestamp, and writes it atomically.
func (s *Store) Create(req Request, snapA, snapB archive.Snapshot, now time.Time) (Material, error) {
	material, err := Build(req, snapA, snapB)
	if err != nil {
		return Material{}, err
	}
	identity := make([]byte, 12)
	if _, err := rand.Read(identity); err != nil {
		return Material{}, fmt.Errorf("issue cross-check id: %w", err)
	}
	material.ID = "cc-" + hex.EncodeToString(identity)
	material.CreatedAt = now.UTC().Format(time.RFC3339Nano)

	raw, err := json.Marshal(material)
	if err != nil {
		return Material{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return Material{}, err
	}
	count := 0
	for _, entry := range entries {
		if entry.Type().IsRegular() && filepath.Ext(entry.Name()) == ".json" {
			count++
		}
	}
	if count >= maxMaterials {
		return Material{}, ErrCapacity
	}
	path := filepath.Join(s.dir, material.ID+".json")
	tmp, err := os.CreateTemp(s.dir, ".crosscheck-*")
	if err != nil {
		return Material{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return Material{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return Material{}, err
	}
	if err := tmp.Close(); err != nil {
		return Material{}, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return Material{}, err
	}
	return material, nil
}

// Load reads back a frozen sheet by id.
func (s *Store) Load(id string) (Material, error) {
	if !materialID.MatchString(id) {
		return Material{}, ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return Material{}, ErrNotFound
	}
	if err != nil {
		return Material{}, err
	}
	var material Material
	if err := json.Unmarshal(raw, &material); err != nil {
		return Material{}, fmt.Errorf("invalid saved cross-check material: %w", err)
	}
	if material.ID != id {
		return Material{}, fmt.Errorf("cross-check key and document disagree")
	}
	return material, nil
}

// List returns all saved sheets as summaries, oldest first.
func (s *Store) List() ([]Summary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	items := make([]Summary, 0, len(entries))
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".json" ||
			!materialID.MatchString(strings.TrimSuffix(entry.Name(), ".json")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var material Material
		if err := json.Unmarshal(raw, &material); err != nil {
			return nil, fmt.Errorf("invalid saved cross-check material: %w", err)
		}
		targets := make([]string, 0, len(material.Rows))
		for _, row := range material.Rows {
			targets = append(targets, row.Target)
		}
		items = append(items, Summary{
			ID: material.ID, CreatedAt: material.CreatedAt, Title: material.Request.Title,
			ElapsedMS: material.Request.ElapsedMS, A: material.Request.A, B: material.Request.B,
			Targets: targets,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt < items[j].CreatedAt
		}
		return items[i].ID < items[j].ID
	})
	return items, nil
}
