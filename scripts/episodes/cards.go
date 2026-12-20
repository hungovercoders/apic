package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// The cards are HTML in the docs theme, rendered by headless Chromium at
// the canvas size; the thumbnail is the same at YouTube's 1280x720.

const logoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" role="img" aria-label="apic"><rect width="64" height="64" rx="8" fill="#f5a524"/><path d="M14 22 L24 32 L14 42" fill="none" stroke="#17130a" stroke-width="5.5" stroke-linecap="square" stroke-linejoin="miter"/><path d="M31 43 L45 21 L52 43" fill="none" stroke="#17130a" stroke-width="5.5" stroke-linecap="square" stroke-linejoin="miter"/></svg>`

// headFont is the site's typeface for headings and code, with the mono
// font every recording machine has behind it.
const headFont = `"IBM Plex Mono","DejaVu Sans Mono",monospace`

// plexFiles is where `task docs:install` leaves the site's typeface.
const plexFiles = "website/node_modules/@fontsource/ibm-plex-mono/files"

// fontFace is the CSS that gives a card the site's typeface, read from
// the site's packages under root so a card needs no installed font. It is
// empty when the packages are not installed, and the cards fall back.
func fontFace(root string) template.CSS {
	var b strings.Builder
	files := os.DirFS(filepath.Join(root, plexFiles))
	for _, weight := range []string{"400", "600"} {
		data, err := fs.ReadFile(files, "ibm-plex-mono-latin-"+weight+"-normal.woff2")
		if err != nil {
			return ""
		}
		fmt.Fprintf(&b, "@font-face{font-family:\"IBM Plex Mono\";font-weight:%s;src:url(data:font/woff2;base64,%s)}", weight, base64.StdEncoding.EncodeToString(data))
	}
	return template.CSS(b.String()) //nolint:gosec // the site's own font files
}

var cardTmpl = template.Must(template.New("card").Funcs(template.FuncMap{"hl": highlight, "lines": lines}).Parse(`<!doctype html><html><head><meta charset="utf-8"><style>{{.Face}}
html,body{margin:0;width:1920px;height:1080px;background:` + bg + `;color:#d6d2c8;font-family:Inter,sans-serif;overflow:hidden}
.wrap{position:absolute;inset:0;display:flex;flex-direction:column;justify-content:center;padding:0 160px 90px;box-sizing:border-box}
.series{font-size:36px;color:#ffd58a;letter-spacing:.02em}
h1{font-size:80px;line-height:1.12;margin:20px 0 28px;font-weight:600;letter-spacing:-.02em;color:#fff}
h1::after{content:"";display:inline-block;width:.55em;height:.9em;margin-left:.12em;vertical-align:-.06em;background:#f5a524}
h1,h2{font-family:` + headFont + `}
h2{font-size:60px;line-height:1.15;margin:0 0 36px;font-weight:600;letter-spacing:-.02em;color:#fff}
.logo{position:absolute;top:72px;right:160px;width:140px;height:140px}
.logo svg{width:140px;height:140px}
code,pre{font-family:` + headFont + `}
pre{font-size:32px;line-height:1.5;margin:0;color:#d6d2c8;white-space:pre-wrap}
pre .hl,td .hl{color:#f5a524}
.cmds{display:grid;grid-template-columns:1fr 1fr;gap:28px 48px}
.cmd{background:#1b1a17;border:1px solid #3a372f;border-radius:6px;padding:26px 32px}
.cmd .os{font-size:26px;color:#ffd58a;margin-bottom:12px}
.cmd pre{font-size:28px;color:#f5a524;word-break:break-all}
table{border-collapse:collapse;font-size:30px;width:100%}
td{padding:10px 24px 10px 0;vertical-align:top;border-bottom:1px solid #3a372f}
td:first-child{white-space:nowrap;color:#f5a524;font-family:` + headFont + `;font-size:28px}
.dim{color:#9a9486}
.foot{position:absolute;left:160px;bottom:120px;font-size:30px;color:#9a9486}
.foot .hl{color:#f5a524;font-family:Inter,sans-serif}
</style></head><body><div class="logo">{{.Logo}}</div><div class="wrap">
{{if .Card.Series}}<div class="series">{{.Card.Series}}</div>{{end}}
{{if .Card.Title}}<h1>{{lines .Card.Title}}</h1>{{end}}
{{if .Card.Heading}}<h2>{{.Card.Heading}}</h2>{{end}}
{{if .Card.Commands}}<div class="cmds">{{range .Card.Commands}}<div class="cmd"><div class="os">{{.Label}}</div><pre>{{.Command}}</pre></div>{{end}}</div>{{end}}
{{if .Card.Table}}<table>{{range .Card.Table}}<tr>{{range .}}<td>{{hl .}}</td>{{end}}</tr>{{end}}</table>{{end}}
{{if .Card.Text}}<pre>{{hl .Card.Text}}</pre>{{end}}
{{if .Card.Foot}}<div class="foot">{{hl .Card.Foot}}</div>{{end}}
</div></body></html>`))

var thumbTmpl = template.Must(template.New("thumb").Funcs(template.FuncMap{"lines": lines}).Parse(`<!doctype html><html><head><meta charset="utf-8"><style>{{.Face}}
html,body{margin:0;width:1280px;height:720px;background:` + bg + `;overflow:hidden;font-family:Inter,sans-serif;color:#fff}
.l{position:absolute;left:64px;top:64px;width:600px}
.logo svg{width:120px;height:120px}
.n{font-size:150px;font-weight:600;line-height:1;margin-top:24px;color:#f5a524;font-family:` + headFont + `}
.t{font-size:56px;font-weight:600;line-height:1.12;margin-top:16px;letter-spacing:-.02em;font-family:` + headFont + `}
.s{font-size:30px;color:#ffd58a;margin-top:22px}
.shot{position:absolute;left:660px;top:90px;width:900px;border-radius:8px;overflow:hidden;box-shadow:14px 14px 0 #f5a524;border:2px solid #3a372f;transform:rotate(-3deg)}
.shot img{display:block;width:900px}
</style></head><body>
<div class="l"><div class="logo">{{.Logo}}</div><div class="n">#{{.Lesson}}</div><div class="t">{{lines .Words}}</div><div class="s">From zero to apic</div></div>
<div class="shot"><img src="{{.Shot}}"></div>
</body></html>`))

var reTick = regexp.MustCompile("`([^`]+)`")

// highlight escapes text, then turns backtick spans into highlighted
// spans and dims a leading "$ " prompt on each line.
func highlight(s string) template.HTML {
	esc := template.HTMLEscapeString(s)
	esc = reTick.ReplaceAllString(esc, `<code class="hl">$1</code>`)
	var out []string
	for _, line := range strings.Split(esc, "\n") {
		if strings.HasPrefix(line, "$ ") {
			line = `<span class="dim">$</span>` + line[1:]
		}
		out = append(out, line)
	}
	return template.HTML(strings.Join(out, "\n")) //nolint:gosec // escaped above; the only markup is what this function added
}

// lines escapes text and turns its newlines into line breaks.
func lines(s string) template.HTML {
	return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(s), "\n", "<br>")) //nolint:gosec // escaped above
}

// renderCard writes a card's HTML next to the PNG it becomes.
func renderCard(c *Card, html string) error {
	var b bytes.Buffer
	err := cardTmpl.Execute(&b, struct {
		Face template.CSS
		Logo template.HTML
		Card *Card
	}{fontFace("."), template.HTML(logoSVG), c}) //nolint:gosec // a constant of this file
	if err != nil {
		return err
	}
	return os.WriteFile(html, b.Bytes(), 0o600)
}

// renderThumb writes the thumbnail's HTML; shot is the PNG it frames.
func renderThumb(ep *Episode, shot, html string) error {
	var b bytes.Buffer
	err := thumbTmpl.Execute(&b, struct {
		Face   template.CSS
		Logo   template.HTML
		Lesson int
		Words  string
		Shot   string
	}{fontFace("."), template.HTML(logoSVG), ep.Lesson, ep.Thumbnail.Words, shot}) //nolint:gosec // a constant of this file
	if err != nil {
		return err
	}
	return os.WriteFile(html, b.Bytes(), 0o600)
}

// findChromium is the browser the cards are rendered with: $CHROMIUM, or
// the first of the usual names on PATH.
func findChromium() (string, error) {
	if p := os.Getenv("CHROMIUM"); p != "" {
		return p, nil
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no chromium, chromium-browser or google-chrome on PATH; set CHROMIUM to the browser to render the cards with")
}

// screenshot renders an HTML file to a PNG of the given size. Chromium
// refuses to run as root without --no-sandbox, which a container's build
// usually is.
func screenshot(chromium, html, png string, w, h int) error {
	abs, err := filepath.Abs(html)
	if err != nil {
		return err
	}
	args := []string{"--headless=new", "--disable-gpu", "--hide-scrollbars",
		fmt.Sprintf("--window-size=%d,%d", w, h), "--screenshot=" + png, "file://" + abs}
	if os.Geteuid() == 0 {
		args = append([]string{"--no-sandbox"}, args...)
	}
	cmd := exec.Command(chromium, args...) //nolint:gosec // the browser found on PATH or named by CHROMIUM, on a file this process wrote; nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("chromium: %w\n%s", err, out)
	}
	if _, err := os.Stat(png); err != nil {
		return fmt.Errorf("chromium wrote nothing for %s", html)
	}
	return nil
}
