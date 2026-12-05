package project

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// AllowExecEnv is the environment variable that approves `# @auth exec`
// for every project the process runs, for CI and other places with nobody
// to run `apic trust`.
const AllowExecEnv = "APIC_ALLOW_EXEC"

// ConfigDirEnv overrides the directory apic keeps its per-user state in.
const ConfigDirEnv = "APIC_CONFIG_DIR"

// trustFile is the list of projects a user has approved, under the user's
// own configuration directory: nothing a project ships can add to it.
type trustFile struct {
	Exec []string `json:"exec"` // real paths of project roots
}

// TrustPath is where the approvals are kept.
func TrustPath() (string, error) {
	if dir := os.Getenv(ConfigDirEnv); dir != "" {
		return filepath.Join(dir, "trusted.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "apic", "trusted.json"), nil
}

// TrustKey is the name a project root is approved under: its real,
// absolute path, so a symlink to it is the same project.
func TrustKey(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func readTrust() (string, trustFile, error) {
	var t trustFile
	path, err := TrustPath()
	if err != nil {
		return "", t, err
	}
	data, err := os.ReadFile(path) //nolint:gosec // apic's own file under the user's config directory
	if errors.Is(err, fs.ErrNotExist) {
		return path, t, nil
	}
	if err != nil {
		return path, t, err
	}
	if err := json.Unmarshal(data, &t); err != nil {
		return path, t, err
	}
	return path, t, nil
}

// ExecTrusted reports whether the person running apic has approved
// `# @auth exec` for the project at root: with `apic trust`, or for this
// process with APIC_ALLOW_EXEC. The project's own auth.allowExec says it
// wants commands run; this says its user agreed.
func ExecTrusted(root string) bool {
	if on, err := strconv.ParseBool(os.Getenv(AllowExecEnv)); err == nil && on {
		return true
	}
	_, t, err := readTrust()
	return err == nil && slices.Contains(t.Exec, TrustKey(root))
}

// ExecTrustListed reports whether root is in the approvals file, leaving
// APIC_ALLOW_EXEC out of it.
func ExecTrustListed(root string) bool {
	_, t, err := readTrust()
	return err == nil && slices.Contains(t.Exec, TrustKey(root))
}

// SetExecTrust records (or, with on false, removes) the approval for the
// project at root, and reports the root's key and whether the file changed.
func SetExecTrust(root string, on bool) (key string, changed bool, err error) {
	key = TrustKey(root)
	path, t, err := readTrust()
	if err != nil {
		return key, false, err
	}
	i := slices.Index(t.Exec, key)
	switch {
	case on && i < 0:
		t.Exec = append(t.Exec, key)
		slices.Sort(t.Exec)
	case !on && i >= 0:
		t.Exec = slices.Delete(t.Exec, i, i+1)
	default:
		return key, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return key, false, err
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return key, false, err
	}
	return key, true, os.WriteFile(path, append(data, '\n'), 0o600)
}
