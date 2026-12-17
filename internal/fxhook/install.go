// Package fxhook installs the fx-lark skill guard into fx's profile hooks.
package fxhook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"fx-lark/internal/config"
)

const HookID = "fx-lark-skill-guard"

func ProfileDir() string {
	if dir := os.Getenv("FX_HOME"); dir != "" && filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(config.HomeDir(), ".fx")
}

func readJSONObject(path string) (map[string]any, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	if len(raw) == 0 {
		return map[string]any{}, true, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", path, err)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, true, nil
}

func writeJSONObject(path string, obj map[string]any) error {
	raw, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removeGuard(groups []any) ([]any, bool) {
	var out []any
	changed := false
	for _, group := range groups {
		groupMap, ok := group.(map[string]any)
		if !ok {
			out = append(out, group)
			continue
		}
		handlers, ok := groupMap["hooks"].([]any)
		if !ok {
			out = append(out, group)
			continue
		}
		var kept []any
		for _, handler := range handlers {
			handlerMap, ok := handler.(map[string]any)
			if ok {
				if id, _ := handlerMap["id"].(string); id == HookID {
					changed = true
					continue
				}
			}
			kept = append(kept, handler)
		}
		if len(kept) == 0 && len(handlers) > 0 {
			continue
		}
		groupMap["hooks"] = kept
		out = append(out, groupMap)
	}
	return out, changed
}

// Install writes/merges the PreToolUse skill guard into profileDir/hooks.json
// and enables experimental.hooks in profileDir/settings.json.
func Install(profileDir, exePath string) (hookPath, settingsPath string, err error) {
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return "", "", err
	}
	hookPath = filepath.Join(profileDir, "hooks.json")
	top, _, err := readJSONObject(hookPath)
	if err != nil {
		return "", "", err
	}
	hooksMap, _ := top["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = map[string]any{}
	}
	groups, _ := hooksMap["PreToolUse"].([]any)
	groups, _ = removeGuard(groups)
	groups = append(groups, map[string]any{
		"matcher": "skill|Skill|toolbox|read_file|grep_files|glob_files|shell|write_file|edit_file",
		"hooks": []any{map[string]any{
			"type":    "command",
			"id":      HookID,
			"command": []any{exePath, "hook-skill-guard"},
		}},
	})
	hooksMap["PreToolUse"] = groups
	top["hooks"] = hooksMap
	if err := writeJSONObject(hookPath, top); err != nil {
		return "", "", err
	}

	settingsPath = filepath.Join(profileDir, "settings.json")
	settings, _, err := readJSONObject(settingsPath)
	if err != nil {
		return "", "", err
	}
	experimental, _ := settings["experimental"].(map[string]any)
	if experimental == nil {
		experimental = map[string]any{}
	}
	experimental["hooks"] = true
	settings["experimental"] = experimental
	if err := writeJSONObject(settingsPath, settings); err != nil {
		return "", "", err
	}
	return hookPath, settingsPath, nil
}

// Uninstall removes only the fx-lark guard from profileDir/hooks.json.
func Uninstall(profileDir string) (hookPath string, changed bool, err error) {
	hookPath = filepath.Join(profileDir, "hooks.json")
	top, exists, err := readJSONObject(hookPath)
	if err != nil || !exists {
		return hookPath, false, err
	}
	hooksMap, _ := top["hooks"].(map[string]any)
	if hooksMap == nil {
		return hookPath, false, nil
	}
	groups, _ := hooksMap["PreToolUse"].([]any)
	groups, changed = removeGuard(groups)
	if !changed {
		return hookPath, false, nil
	}
	if len(groups) > 0 {
		hooksMap["PreToolUse"] = groups
	} else {
		delete(hooksMap, "PreToolUse")
	}
	if len(hooksMap) > 0 {
		top["hooks"] = hooksMap
	} else {
		delete(top, "hooks")
	}
	if err := writeJSONObject(hookPath, top); err != nil {
		return hookPath, false, err
	}
	return hookPath, true, nil
}
