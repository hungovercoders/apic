package selector

import (
	"strings"
	"testing"
)

const catalog = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE catalog [ <!ENTITY big "&big;&big;&big;"> ]>
<cat:catalog xmlns:cat="urn:example:catalog" updated="2026-12-24">
  <book id="b1" lang="en">
    <title>Dune</title>
    <author>Frank Herbert</author>
    <price currency="GBP">8.99</price>
  </book>
  <book id="b2" lang="fr">
    <title> Le Petit Prince </title>
    <price currency="EUR">6.50</price>
    <tags><tag>classic</tag><tag>short</tag></tags>
  </book>
  <book id="b3" lang="en">
    <title>Emma <![CDATA[& friends]]> &amp; more</title>
  </book>
  <magazine id="m1"><title>Wired</title></magazine>
</cat:catalog>`

func TestXPath(t *testing.T) {
	resp := &Response{Body: []byte(catalog)}
	for sel, want := range map[string]string{
		"body/catalog/book/title":                  "Dune",
		"body/catalog/book[2]/title":               "Le Petit Prince",
		"body/catalog/book[last()]/title":          "Emma & friends & more",
		"body//title":                              "Dune",
		"body//magazine/title":                     "Wired",
		"body/catalog/@updated":                    "2026-12-24",
		"body//book[@lang='fr']/price":             "6.50",
		"body//book[@lang=\"fr\"]/price/@currency": "EUR",
		"body//book[title='Dune']/author":          "Frank Herbert",
		"body//book[author]/@id":                   "",
		"body//book[@id='b2']//tag[2]":             "short",
		"body//tag[text()='classic']":              "classic",
		"body//book[@lang='en'][2]/@id":            "b3",
		"body/catalog/*[4]/title":                  "Wired",
		"body/cat:catalog/book/@id":                "b1",
		"body//price/text()":                       "8.99",
		"body//book[2]/tags":                       "classicshort",
		"body.count(//book)":                       "3",
		"body.count(//book[@lang='en'])":           "2",
		"body.count(//title)":                      "4",
		"body.count(//nothing)":                    "0",
		"body.count(/catalog/*)":                   "4",
	} {
		if sel == "body//book[author]/@id" {
			if err := Check(sel); err == nil {
				t.Errorf("%s: a bare child predicate was accepted", sel)
			}
			continue
		}
		if err := Check(sel); err != nil {
			t.Errorf("Check(%s): %v", sel, err)
			continue
		}
		got, ok, err := SelectValue(resp, sel)
		if err != nil || !ok || got.Text != want {
			t.Errorf("%s = %q ok=%v err=%v, want %q", sel, got.Text, ok, err, want)
		}
		if wantKind := map[bool]Kind{true: KindNumber, false: KindString}[strings.HasPrefix(sel, "body.count(")]; got.Kind != wantKind {
			t.Errorf("%s is a %s", sel, got.Kind)
		}
	}
	// Nothing selected is "not there", which `exists` and a comparison read.
	for _, sel := range []string{"body//book[9]/title", "body/other", "body//book/@missing", "body//book[@lang='de']"} {
		if _, ok, err := SelectValue(resp, sel); ok || err != nil {
			t.Errorf("%s: ok=%v err=%v", sel, ok, err)
		}
	}
	// The selector is read whole by the assertion parser, spaces in a
	// predicate included.
	if sel, rest := Leading("body//book[title='Le Petit Prince']/@id == b2"); sel != "body//book[title='Le Petit Prince']/@id" || rest != "== b2" {
		t.Errorf("Leading: %q %q", sel, rest)
	}
}

func TestXPathRefusesWhatItDoesNotDo(t *testing.T) {
	for _, sel := range []string{
		"body/", "body/a/", "body//", "body/a[", "body/a[0]", "body/a[x]", "body/a[@id=b1]", "body/a/..", "body/a/.",
		"body/a/following-sibling::b", "body/a|/b", "body/string(a)", "body/a/@id/b", "body/a/text()/b", "body.count(a)", "body.count(/a",
		"body/a[position()=1]", "body/a[b>1]",
	} {
		if err := Check(sel); err == nil {
			t.Errorf("%s was accepted", sel)
		}
	}
}

func TestXPathOverHTML(t *testing.T) {
	page := `<!DOCTYPE html><html><head><title>Sign in &middot; Example</title><meta charset=utf-8>
<link rel="stylesheet" href="/a.css"></head>
<BODY><h1 class=title>Welcome<br>back</h1>
<form action="/login" method="post"><input type="hidden" name="csrf" value="tok-123"><input name=user></form>
<ul><li>one</li><li>two</li><li>three</li></ul><p>unclosed
</BODY></html>`
	resp := &Response{Body: []byte(page)}
	for sel, want := range map[string]string{
		"body/html/head/title":                "Sign in · Example",
		"body//input[@name='csrf']/@value":    "tok-123",
		"body//form/@action":                  "/login",
		"body//h1":                            "Welcomeback",
		"body.count(//li)":                    "3",
		"body//LI[2]":                         "two",
		"body//meta/@charset":                 "utf-8",
		"body//h1/@class":                     "title",
		"body.count(//input)":                 "2",
		"body//link[@rel='stylesheet']/@href": "/a.css",
	} {
		got, ok, err := SelectValue(resp, sel)
		if err != nil || !ok || got.Text != want {
			t.Errorf("%s = %q ok=%v err=%v, want %q", sel, got.Text, ok, err, want)
		}
	}
}

// A document cannot make apic expand entities, recurse without end or
// hold more than it should.
func TestXPathBoundsTheDocument(t *testing.T) {
	bomb := `<?xml version="1.0"?><!DOCTYPE lolz [<!ENTITY lol "lol"><!ENTITY lol2 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">
<!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">]><lolz>&lol3;</lolz>`
	if got, ok, err := SelectValue(&Response{Body: []byte(bomb)}, "body/lolz"); err == nil && ok && len(got.Text) > 100 {
		t.Errorf("an entity was expanded to %d bytes", len(got.Text))
	}
	xxe := `<?xml version="1.0"?><!DOCTYPE r [<!ENTITY x SYSTEM "file:///etc/passwd">]><r>&x;</r>`
	if got, _, _ := SelectValue(&Response{Body: []byte(xxe)}, "body/r"); strings.Contains(got.Text, "root:") {
		t.Errorf("an external entity was read: %q", got.Text)
	}
	deep := strings.Repeat("<a>", maxXMLDepth+10) + "x" + strings.Repeat("</a>", maxXMLDepth+10)
	if _, _, err := SelectValue(&Response{Body: []byte(deep)}, "body//a"); err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Errorf("a document %d deep: %v", maxXMLDepth+10, err)
	}
	wide := "<r>" + strings.Repeat("<a/>", maxXMLNodes+10) + "</r>"
	if _, _, err := SelectValue(&Response{Body: []byte(wide)}, "body.count(//a)"); err == nil {
		t.Error("a document past the node limit was read")
	}
	for _, body := range []string{"", "plain text", `{"json": true}`, "<?xml version=\"1.0\" encoding=\"UTF-16\"?><a/>"} {
		if _, ok, err := SelectValue(&Response{Body: []byte(body)}, "body//a"); ok || err == nil {
			t.Errorf("%q: ok=%v err=%v", body, ok, err)
		}
	}
	// The document is read once for a response, however many selectors ask.
	resp := &Response{Body: []byte(catalog)}
	_, _, _ = SelectValue(resp, "body//title")
	doc := resp.xmlDoc
	_, _, _ = SelectValue(resp, "body.count(//book)")
	if resp.xmlDoc != doc || doc == nil {
		t.Error("the document was read again")
	}
}
