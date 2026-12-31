// Package accountadmin ports legacy providers/account_admin.py (file helpers
// half): path containment, safe stems, atomic JSON writes, label/enabled writes
// and the trash folder layout.
package accountadmin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// AccountFileError mirrors legacy AccountFileError.
type AccountFileError struct{ Message string }

func (e *AccountFileError) Error() string { return e.Message }

// LabelMax is legacy LABEL_MAX (120).
const LabelMax = 120

// safeStemMax is legacy _SAFE_STEM_MAX (96).
const safeStemMax = 96

// CheckedPath mirrors legacy checked_path(path, accounts_dir, account_id):
// path nil/empty -> "account '<id>' has no backing file (imported in memory only)";
// outside accounts_dir -> "account '<id>' resolves outside its account pool";
// not a regular file -> "account file is missing: <path>".
func CheckedPath(path, accountsDir, accountID string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", &AccountFileError{Message: fmt.Sprintf("account %q has no backing file (imported in memory only)", accountID)}
	}
	rootAbs, err1 := filepath.Abs(accountsDir)
	targetAbs, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil || !insideDir(targetAbs, rootAbs) {
		return "", &AccountFileError{Message: fmt.Sprintf("account %q resolves outside its account pool", accountID)}
	}
	info, err := os.Stat(targetAbs)
	if err != nil || !info.Mode().IsRegular() {
		return "", &AccountFileError{Message: "account file is missing: " + targetAbs}
	}
	return targetAbs, nil
}

func insideDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// SafeStem mirrors legacy safe_stem: only alphanumerics (Unicode, matching
// Python str.isalnum) and "._-" survive, dot runs collapse, leading/trailing
// dots stripped, at most 96 runes; empty raises AccountFileError("<value> cannot name a file").
func SafeStem(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	var b strings.Builder
	for _, r := range trimmed {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	cleaned := b.String()
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", ".")
	}
	cleaned = strings.Trim(cleaned, ".")
	runes := []rune(cleaned)
	if len(runes) > safeStemMax {
		cleaned = string(runes[:safeStemMax])
	}
	if cleaned == "" {
		return "", &AccountFileError{Message: fmt.Sprintf("%q cannot name a file", value)}
	}
	return cleaned, nil
}

// ReadJSON mirrors legacy read_json(path).
func ReadJSON(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &AccountFileError{Message: fmt.Sprintf("cannot read %s: %v", path, err)}
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, &AccountFileError{Message: fmt.Sprintf("cannot read %s: %v", path, err)}
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, &AccountFileError{Message: fmt.Sprintf("%s does not hold a JSON object", path)}
	}
	return object, nil
}

// WriteJSONAtomic mirrors legacy write_json_atomic: <name>.admin.tmp then rename,
// JSON indent 2 + trailing newline, UTF-8 no HTML escaping (ensure_ascii=False).
func WriteJSONAtomic(path string, data map[string]any) error {
	target := filepath.Clean(path)
	tmp := filepath.Join(filepath.Dir(target), filepath.Base(target)+".admin.tmp")
	raw, err := marshalEnsureASCIIFalse(data)
	if err != nil {
		return &AccountFileError{Message: fmt.Sprintf("cannot write %s: %v", target, err)}
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		_ = os.Remove(tmp)
		return &AccountFileError{Message: fmt.Sprintf("cannot write %s: %v", target, err)}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return &AccountFileError{Message: fmt.Sprintf("cannot write %s: %v", target, err)}
	}
	return nil
}

func marshalEnsureASCIIFalse(data map[string]any) ([]byte, error) {
	// encoding/json SetIndent keeps UTF-8 runes unescaped (only HTML chars <>&
	// are escaped by default; disable via Encoder).
	return marshalJSONNoEscape(data)
}

func marshalJSONNoEscape(data map[string]any) ([]byte, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&writerShim{b: &buf})
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return nil, err
	}
	// Encoder adds a newline; strip one trailing newline so caller appends exactly one.
	s := strings.TrimSuffix(buf.String(), "\n")
	return []byte(s), nil
}

type writerShim struct{ b *strings.Builder }

func (w *writerShim) Write(p []byte) (int, error) { return w.b.Write(p) }

// SetEnabled mirrors legacy set_enabled(path, enabled).
func SetEnabled(path string, enabled bool) error {
	data, err := ReadJSON(path)
	if err != nil {
		return err
	}
	data["enabled"] = enabled
	return WriteJSONAtomic(path, data)
}

// SetField mirrors legacy set_field(path, key, value).
func SetField(path, key string, value any) error {
	data, err := ReadJSON(path)
	if err != nil {
		return err
	}
	data[key] = value
	return WriteJSONAtomic(path, data)
}

// SetLabel mirrors legacy set_label(path, label): trims, caps at 120 runes,
// deletes the key on blank, returns the cleaned label.
func SetLabel(path, label string) (string, error) {
	cleaned := strings.TrimSpace(label)
	runes := []rune(cleaned)
	if len(runes) > LabelMax {
		cleaned = string(runes[:LabelMax])
	}
	data, err := ReadJSON(path)
	if err != nil {
		return "", err
	}
	if cleaned != "" {
		data["label"] = cleaned
	} else {
		delete(data, "label")
	}
	if err := WriteJSONAtomic(path, data); err != nil {
		return "", err
	}
	return cleaned, nil
}

// Trash mirrors legacy trash(path, data_root, account_id): moves to
// <data_root>/trash/<YYYYMMDD-HHMMSS>/<name> (or "<stem>-<account_id[:8]><suffix>"
// if already present).
func Trash(path, dataRoot, accountID string) (string, error) {
	source := filepath.Clean(path)
	stamp := time.Now().Format("20060102-150405")
	folder := filepath.Join(dataRoot, "trash", stamp)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", &AccountFileError{Message: fmt.Sprintf("cannot create trash folder: %v", err)}
	}
	destination := filepath.Join(folder, filepath.Base(source))
	if _, err := os.Stat(destination); err == nil {
		ext := filepath.Ext(source)
		stem := strings.TrimSuffix(filepath.Base(source), ext)
		idPrefix := accountID
		if runes := []rune(idPrefix); len(runes) > 8 {
			idPrefix = string(runes[:8])
		}
		destination = filepath.Join(folder, stem+"-"+idPrefix+ext)
	}
	if err := moveFile(source, destination); err != nil {
		return "", &AccountFileError{Message: fmt.Sprintf("cannot move %s: %v", source, err)}
	}
	return destination, nil
}

func moveFile(source, dest string) error {
	if err := os.Rename(source, dest); err == nil {
		return nil
	}
	// cross-device fallback: read + write + remove
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	info, _ := os.Stat(source)
	mode := os.FileMode(0o644)
	if info != nil {
		mode = info.Mode().Perm()
	}
	if err := os.WriteFile(dest, raw, mode); err != nil {
		return err
	}
	return os.Remove(source)
}

// AccountsDirOf mirrors legacy accounts_dir_of(account_file, fallback).
func AccountsDirOf(accountFile, fallback string) string {
	raw := strings.TrimSpace(accountFile)
	if raw == "" {
		return filepath.Join(fallback, "accounts")
	}
	if strings.EqualFold(filepath.Ext(raw), ".json") {
		return filepath.Dir(raw)
	}
	return raw
}
