package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// A spoken voice: the narration's lines read by a text-to-speech
// command, one clip a line, in the layout LoadVoice reads, so an episode
// can be voiced with no one at a microphone. The command is any that
// reads a line of text on its input and writes the clip to the path in
// OUT; Piper, an offline voice, is the one the template names.

// PronounceFile is how to say what a voice would otherwise read as
// spelt: a line is `word = how to say it`, matched as a whole word. It
// changes what is spoken and never the caption.
const PronounceFile = "docs/learn/pronounce.txt"

// spokenFile, in an episode's voice directory, is what each clip was made
// from, so a rebuild speaks only the lines that changed.
const spokenFile = "spoken.json"

// Pronunciations reads PronounceFile; without one, every word is read as
// it is spelt.
func Pronunciations(root string) (map[string]string, error) {
	f, err := os.Open(filepath.Join(root, PronounceFile)) //nolint:gosec // a file of this repository
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	says := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		word, say, ok := strings.Cut(line, "=")
		if word, say = strings.TrimSpace(word), strings.TrimSpace(say); !ok || word == "" || say == "" {
			return nil, fmt.Errorf("%s:%d: want `word = how to say it`", PronounceFile, n)
		}
		says[word] = say
	}
	return says, sc.Err()
}

var reWord = regexp.MustCompile(`[A-Za-z0-9]+`)

// Spoken is a line as the voice is given it: each whole word the table
// names replaced by how to say it.
func Spoken(line string, says map[string]string) string {
	return reWord.ReplaceAllStringFunc(line, func(w string) string {
		if say, ok := says[w]; ok {
			return say
		}
		return w
	})
}

// Speak writes each episode's lines as clips under dir/NN, numbered by
// cue, by running tts once a line. A clip whose line, pronunciation and
// command are what they were is kept; one past the last line is removed.
func Speak(root string, eps []*Episode, dir, tts string, w io.Writer) error {
	if strings.TrimSpace(tts) == "" {
		return errors.New(`-speak needs -tts, the command that reads a line on its input and writes the clip to $OUT, e.g. -tts 'piper --model en_GB-alan-medium.onnx --output_file "$OUT"'`)
	}
	says, err := Pronunciations(root)
	if err != nil {
		return err
	}
	for _, ep := range eps {
		if err := speakOne(ep, filepath.Join(dir, ep.Name), tts, says, w); err != nil {
			return fmt.Errorf("%s: %w", ep.Name, err)
		}
	}
	return nil
}

func speakOne(ep *Episode, dir, tts string, says map[string]string, w io.Writer) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	was := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(dir, spokenFile)); err == nil { //nolint:gosec // this command's own record
		_ = json.Unmarshal(data, &was)
	}
	now := map[string]string{}
	spoke := 0
	lines := ep.Lines()
	for i, line := range lines {
		cue := fmt.Sprintf("%03d", i+1)
		clip := filepath.Join(dir, cue+".wav")
		text := Spoken(line, says)
		now[cue] = fingerprint(tts, text)
		if _, err := os.Stat(clip); err == nil && was[cue] == now[cue] {
			continue
		}
		cmd := exec.Command("sh", "-c", tts) //nolint:gosec // the text-to-speech command the person running this gave, on their own machine; nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		cmd.Stdin = strings.NewReader(text + "\n")
		cmd.Env = append(os.Environ(), "OUT="+clip)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("cue %s: %w\n%s", cue, err, out)
		}
		if _, err := os.Stat(clip); err != nil {
			return fmt.Errorf("cue %s: the command wrote no clip at $OUT (%s)", cue, clip)
		}
		spoke++
	}
	// A clip this command wrote for a line the episode no longer has
	// would stop the build as a surplus one.
	for cue := range was {
		if n, err := strconv.Atoi(cue); err == nil && n > len(lines) {
			_ = os.Remove(filepath.Join(dir, cue+".wav"))
		}
	}
	data, err := json.MarshalIndent(now, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, spokenFile), append(data, '\n'), 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "%s: spoke %d of %d lines into %s\n", ep.Name, spoke, len(lines), dir)
	return nil
}
