package inject

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// Store is legacy api/injection_store.py InjectionStore: thread-safe,
// file-backed block list with atomic writes.
type Store struct {
	mu     sync.Mutex
	path   string
	blocks []Block
}

// NewStore mirrors InjectionStore(path): reloads on construction.
func NewStore(path string) *Store {
	s := &Store{path: path, blocks: []Block{}}
	s.Reload()
	return s
}

// Reload reloads from disk under lock.
func (s *Store) Reload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocks = s.readLocked()
}

func (s *Store) readLocked() []Block {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Block{}
		}
		log.Printf("injection: cannot read %s: %v", s.path, err)
		return []Block{}
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("injection: %s is not valid JSON: %v", s.path, err)
		return []Block{}
	}
	return CoerceBlocks(payload)
}

// Blocks returns a copy of the current list.
func (s *Store) Blocks() []Block {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Block, len(s.blocks))
	copy(out, s.blocks)
	return out
}

// ForRequest returns only blocks that apply to (platform, keyID).
func (s *Store) ForRequest(platform, keyID string) []Block {
	all := s.Blocks()
	out := []Block{}
	for _, block := range all {
		if block.AppliesTo(platform, keyID) {
			out = append(out, block)
		}
	}
	return out
}

// ToDict mirrors legacy to_dict().
func (s *Store) ToDict() map[string]any {
	return map[string]any{"version": 1, "blocks": ToPayload(s.Blocks())}
}

// Replace swaps the whole list and persists (legacy replace).
func (s *Store) Replace(blocks []Block) []Block {
	payloads := make([]any, 0, len(blocks))
	for _, block := range blocks {
		payloads = append(payloads, block.ToDict())
	}
	clean := CoerceBlocks(payloads)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocks = clean
	s.writeLocked(clean)
	out := make([]Block, len(clean))
	copy(out, clean)
	return out
}

// Upsert updates by id or appends, enforcing MaxBlocks on append (legacy upsert).
func (s *Store) Upsert(block Block) ([]Block, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := make([]Block, len(s.blocks))
	copy(current, s.blocks)
	found := false
	for index, existing := range current {
		if existing.ID == block.ID {
			current[index] = block
			found = true
			break
		}
	}
	if !found {
		if len(current) >= MaxBlocks {
			return nil, &StoreError{Message: "too many blocks (max 32)"}
		}
		current = append(current, block)
	}
	payloads := make([]any, 0, len(current))
	for _, item := range current {
		payloads = append(payloads, item.ToDict())
	}
	clean := CoerceBlocks(payloads)
	s.blocks = clean
	s.writeLocked(clean)
	out := make([]Block, len(clean))
	copy(out, clean)
	return out, nil
}

// StoreError carries a legacy ValueError message.
type StoreError struct{ Message string }

func (e *StoreError) Error() string { return e.Message }

// Delete removes block_id from the list and persists (legacy delete).
func (s *Store) Delete(blockID string) []Block {
	s.mu.Lock()
	defer s.mu.Unlock()
	clean := []Block{}
	for _, block := range s.blocks {
		if block.ID != blockID {
			clean = append(clean, block)
		}
	}
	s.blocks = clean
	s.writeLocked(clean)
	out := make([]Block, len(clean))
	copy(out, clean)
	return out
}

func (s *Store) writeLocked(blocks []Block) {
	payload := map[string]any{"version": 1, "blocks": ToPayload(blocks)}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		log.Printf("injection: cannot marshal blocks: %v", err)
		return
	}
	// legacy ensure_ascii=False: Go Marshal escapes HTML chars but keeps UTF-8
	// unescaped otherwise; HTML escape difference in JSON file not load-bearing.
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("injection: cannot write %s: %v", s.path, err)
		return
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.path)+".*.tmp")
	if err != nil {
		log.Printf("injection: cannot write %s: %v", s.path, err)
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		log.Printf("injection: cannot write %s: %v", s.path, err)
		return
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		log.Printf("injection: cannot write %s: %v", s.path, err)
		return
	}
	tmp.Close()
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		log.Printf("injection: cannot write %s: %v", s.path, err)
	}
}
