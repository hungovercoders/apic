package project

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutsideRoot is a path that resolves outside the project root.
var ErrOutsideRoot = errors.New("resolves outside project root")

// Confine resolves rel against dir (an absolute rel as it is), follows
// symlinks, and returns the real path if it lies under root, else
// ErrOutsideRoot. The runner reads and writes files through it, and
// validate checks them with it, so the two agree on what is inside.
func Confine(root, dir, rel string) (string, error) {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	joined := rel
	if !filepath.IsAbs(rel) {
		joined = filepath.Join(dir, rel)
	}
	abs, err := filepath.Abs(joined)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		real = RealPrefix(abs)
	}
	if _, ok := Within(rootReal, real); !ok {
		return "", ErrOutsideRoot
	}
	return real, nil
}

// RealPrefix resolves the symlinks of the longest existing ancestor of a
// path that does not exist yet (a `>> file` into a new directory) and
// keeps the rest as written, so a root under a symlink (macOS's /var is
// /private/var) still contains what it should.
func RealPrefix(abs string) string {
	rest := ""
	for cur := abs; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// ProtectedSaveTarget says why a `>> file` path may not be written, or ""
// when it may. A response body is whatever the server sent, so saving one
// over the files apic, git or an agent act on would let a request file
// rewrite the project's configuration (auth.allowExec among it), its
// requests or a hook: those stay out of reach, as does any file already
// marked executable. --output paths are the user's own and are not checked.
func ProtectedSaveTarget(root, real string) string {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootReal = root
	}
	rel, ok := Within(rootReal, real)
	if !ok {
		rel = real
	}
	parts := strings.Split(filepath.ToSlash(strings.ToLower(rel)), "/")
	for _, dir := range parts[:len(parts)-1] {
		switch dir {
		case ".git", ".apic", ".github", ".githooks", ".claude", ".agents", ".cursor", ".vscode":
			return "under " + dir + "/"
		}
	}
	base := parts[len(parts)-1]
	switch base {
	case ConfigFile, "apic.yml", "http-client.env.json", "http-client.private.env.json", ".mcp.json", ".gitignore", ".gitattributes", ".gitmodules":
		return "a file apic or git is configured by"
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return "an env file"
	}
	switch filepath.Ext(base) {
	case ".http", ".rest", ".feature":
		return "a request or feature file"
	}
	if st, err := os.Stat(real); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
		return "an executable file"
	}
	return ""
}
