package connect

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	apxBlockStart = "# --- apx begin ---"
	apxBlockEnd   = "# --- apx end ---"
)

func mergeJSONFile(path string, mutate func(map[string]any)) (string, error) {
	root := make(map[string]any)
	backupPath, err := readJSONForMerge(path, "valid JSON", &root)
	if err != nil {
		return "", err
	}
	mutate(root)
	return backupPath, writeJSONFile(path, root)
}

func mergeJSONArrayFile(path string, mutate func([]map[string]any) []map[string]any) (string, error) {
	var items []map[string]any
	backupPath, err := readJSONForMerge(path, "a valid JSON array", &items)
	if err != nil {
		return "", err
	}
	items = mutate(items)
	if items == nil {
		items = []map[string]any{}
	}
	return backupPath, writeJSONFile(path, items)
}

// readJSONForMerge decodes an existing JSON/JSONC file into v and backs it up,
// returning the backup path. A missing or blank file leaves v unchanged.
func readJSONForMerge(path, kind string, v any) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	existing, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(existing))) == 0 {
		return "", nil
	}
	if err := json.Unmarshal(stripJSONC(existing), v); err != nil {
		return "", fmt.Errorf("existing %s is not %s: %w", path, kind, err)
	}
	backupPath := path + ".apx.bak"
	_ = os.WriteFile(backupPath, existing, 0o600)
	return backupPath, nil
}

func writeJSONFile(path string, v any) error {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// lookupJSONParent walks all but the last key and returns the object holding it.
func lookupJSONParent(root map[string]any, keys []string) (map[string]any, bool) {
	for _, k := range keys[:len(keys)-1] {
		next, ok := root[k].(map[string]any)
		if !ok {
			return nil, false
		}
		root = next
	}
	_, exists := root[keys[len(keys)-1]]
	return root, exists
}

func deleteJSONKey(root map[string]any, keys ...string) bool {
	parent, ok := lookupJSONParent(root, keys)
	if ok {
		delete(parent, keys[len(keys)-1])
	}
	return ok
}

func hasJSONKey(raw []byte, keys ...string) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) != nil {
		return false
	}
	_, ok := lookupJSONParent(root, keys)
	return ok
}

func jsonKeyConnected(keys ...string) func([]byte) bool {
	return func(raw []byte) bool {
		return hasJSONKey(raw, keys...)
	}
}

func jsonNameIsAPX(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		name, _ := root["name"].(string)
		return strings.EqualFold(name, "apx")
	}
	return false
}

func disconnectJSONKey(keys ...string) func(string) (bool, string, error) {
	return func(path string) (bool, string, error) {
		var removed bool
		bak, err := mergeJSONFile(path, func(root map[string]any) {
			removed = deleteJSONKey(root, keys...)
		})
		if err != nil {
			return false, "", err
		}
		return removed, bak, nil
	}
}

func markerBlockConnected(raw []byte) bool {
	return strings.Contains(string(raw), apxBlockStart)
}

func disconnectMarkerBlock(path string) (bool, string, error) {
	return removeTextBlock(path, apxBlockStart, apxBlockEnd)
}

func disconnectRemoveFile(path string) (bool, string, error) {
	if err := os.Remove(path); err == nil {
		return true, "", nil
	}
	return false, "", nil
}

// setAgentServer registers apx under agent_servers, replacing the legacy acpx entry.
func setAgentServer(path string, entry map[string]any) (string, error) {
	return mergeJSONFile(path, func(root map[string]any) {
		servers, _ := root["agent_servers"].(map[string]any)
		if servers == nil {
			servers = make(map[string]any)
		}
		delete(servers, "acpx")
		servers["apx"] = entry
		root["agent_servers"] = servers
	})
}

// stripJSONC removes // and /* */ comments and trailing commas outside string literals
// so JSONC config files (e.g. Zed / VS Code settings) parse cleanly with encoding/json.
func stripJSONC(src []byte) []byte {
	var noComments []byte
	inStr := false
	escaped := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inStr {
			noComments = append(noComments, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			noComments = append(noComments, c)
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i < len(src) {
				noComments = append(noComments, '\n')
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		noComments = append(noComments, c)
	}

	out := make([]byte, 0, len(noComments))
	inStr = false
	escaped = false
	for i := 0; i < len(noComments); i++ {
		c := noComments[i]
		if inStr {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(noComments) && (noComments[j] == ' ' || noComments[j] == '\t' || noComments[j] == '\n' || noComments[j] == '\r') {
				j++
			}
			if j < len(noComments) && (noComments[j] == '}' || noComments[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func upsertTextBlock(path, startMarker, endMarker, block string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	var existing string
	var backupPath string
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
		backupPath = path + ".apx.bak"
		_ = os.WriteFile(backupPath, raw, 0o600)
	}

	var updated string
	if sIdx := strings.Index(existing, startMarker); sIdx >= 0 {
		if eIdx := strings.Index(existing[sIdx:], endMarker); eIdx >= 0 {
			endPos := sIdx + eIdx + len(endMarker)
			if endPos < len(existing) && existing[endPos] == '\n' {
				endPos++
			}
			updated = existing[:sIdx] + block + existing[endPos:]
		}
	}
	if updated == "" {
		if existing != "" && !strings.HasSuffix(existing, "\n") {
			existing += "\n"
		}
		if existing != "" {
			existing += "\n"
		}
		updated = existing + block
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(updated), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return backupPath, nil
}

func removeTextBlock(path, startMarker, endMarker string) (bool, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, "", err
	}
	existing := string(raw)
	sIdx := strings.Index(existing, startMarker)
	if sIdx < 0 {
		return false, "", nil
	}
	eIdx := strings.Index(existing[sIdx:], endMarker)
	if eIdx < 0 {
		return false, "", nil
	}
	backupPath := path + ".apx.bak"
	_ = os.WriteFile(backupPath, raw, 0o600)

	endPos := sIdx + eIdx + len(endMarker)
	if endPos < len(existing) && existing[endPos] == '\n' {
		endPos++
	}
	// Trim one extra leading blank line if present.
	if sIdx > 0 && existing[sIdx-1] == '\n' && (sIdx == 1 || existing[sIdx-2] == '\n') {
		sIdx--
	}
	updated := existing[:sIdx] + existing[endPos:]
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(updated), 0o600); err != nil {
		return false, "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, "", err
	}
	return true, backupPath, nil
}
