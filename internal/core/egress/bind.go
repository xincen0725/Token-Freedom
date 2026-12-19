package egress

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// BindingError is raised when a binding could not be applied (bad slot,
// missing account, bad file).
type BindingError struct{ msg string }

func (e *BindingError) Error() string { return e.msg }

// SlotID normalises a console value: "direct" and blank both mean unbind.
func SlotID(value any) string {
	slot, _ := value.(string)
	slot = strings.TrimSpace(slot)
	if strings.EqualFold(slot, DIRECT) {
		return ""
	}
	return strings.TrimSpace(slot)
}

// WriteAtomic replaces a credential file without ever leaving a half-written
// one: same-directory temp file + rename makes the swap atomic.
func WriteAtomic(path string, payload map[string]any) error {
	dir := filepath.Dir(path)
	fh, err := os.CreateTemp(dir, ".egress-*.tmp")
	if err != nil {
		return err
	}
	tmp := fh.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if err := writeJSON(fh, payload); err != nil {
		fh.Close()
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeJSON(fh *os.File, payload map[string]any) error {
	enc := json.NewEncoder(fh)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(payload); err != nil {
		return err
	}
	_, err := fh.WriteString("\n")
	return err
}

// CandidateDirs answers where one platform's account files can be. A .json
// path means the files live beside it; a .db path means the adapter migrated
// its accounts into JSON files beside it; anything else is a directory.
func CandidateDirs(accountFile string) []string {
	path := strings.TrimSpace(accountFile)
	if path == "" || path == "." {
		return nil
	}
	ext := filepath.Ext(path)
	if ext == ".json" {
		return []string{filepath.Dir(path)}
	}
	if ext != "" {
		stem := strings.TrimSuffix(filepath.Base(path), ext)
		return []string{filepath.Dir(path), filepath.Join(filepath.Dir(path), stem+"_accounts")}
	}
	return []string{path}
}

// FindAccountFile returns the JSON file whose payload carries uid, or ("", false).
// Matched on content rather than file name.
func FindAccountFile(accountFile, uid string) (string, bool) {
	wanted := strings.TrimSpace(uid)
	if wanted == "" {
		return "", false
	}
	for _, directory := range CandidateDirs(accountFile) {
		info, err := os.Stat(directory)
		if err != nil || !info.IsDir() {
			continue
		}
		// The file named after the uid is the common case; try it first.
		direct := filepath.Join(directory, wanted+".json")
		if _, err := os.Stat(direct); err == nil {
			return direct, true
		}
		matches, _ := filepath.Glob(filepath.Join(directory, "*.json"))
		sort.Strings(matches)
		for _, path := range matches {
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(raw, &data); err != nil {
				continue
			}
			for _, key := range []string{"uid", "account_id", "id", "email", "label"} {
				if value, ok := data[key].(string); ok && strings.TrimSpace(value) == wanted {
					return path, true
				}
			}
		}
	}
	return "", false
}

// BindAccount writes egress_id into one account file and returns what was
// stored. The caller reloads the adapter afterwards.
func BindAccount(accountFile, uid string, egressID any, pool *Pool) (map[string]any, error) {
	slot := SlotID(egressID)
	if slot != "" {
		if pool == nil {
			return nil, &BindingError{msg: fmt.Sprintf("出口槽 %q 不存在（config.toml 与运行时槽位里都没有）", slot)}
		}
		spec, ok := pool.Get(slot)
		if !ok {
			return nil, &BindingError{msg: fmt.Sprintf("出口槽 %q 不存在（config.toml 与运行时槽位里都没有）", slot)}
		}
		if !spec.Enabled {
			return nil, &BindingError{msg: fmt.Sprintf("出口槽 %q 已停用", slot)}
		}
	}
	path, ok := FindAccountFile(accountFile, uid)
	if !ok {
		return nil, &BindingError{msg: fmt.Sprintf("找不到账号 %q 的凭据文件，无法绑定出口", uid)}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, &BindingError{msg: fmt.Sprintf("读取账号文件失败：%v", err)}
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, &BindingError{msg: fmt.Sprintf("读取账号文件失败：%v", err)}
	}
	if slot != "" {
		data["egress_id"] = slot
	} else {
		// Remove both spellings: an account that used egressId keeps its old
		// slot otherwise.
		delete(data, "egress_id")
		delete(data, "egressId")
	}
	if err := WriteAtomic(path, data); err != nil {
		return nil, &BindingError{msg: fmt.Sprintf("写入账号文件失败：%v", err)}
	}
	message := "已改为直连"
	if slot != "" {
		message = "已绑定出口槽 " + slot
	}
	return map[string]any{
		"ok": true, "account_id": uid, "egress_id": slot, "path": path, "message": message,
	}, nil
}
