// Dynamic responses for `apic mock`: a body made up from a response's
// schema on each request, rather than its example read back.

package openapi

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

const (
	// dynamicAttempts is how many bodies are made for one request before
	// the example is served instead: a schema may ask for what nothing
	// here writes (a pattern's text, a `not`), and each try differs.
	dynamicAttempts = 8
	maxDynamicDepth = 6   // as exampleFromSchema: a schema that holds itself ends here
	maxDynamicText  = 256 // the longest string made to reach a maxLength
)

// vary makes a body for a media type from its schema, the nth for its
// route, and returns nil when the example should be served instead: the
// media type has no schema, is not JSON, or no body made in
// dynamicAttempts tries is one the schema allows. Every body returned
// validates against the schema, as `apic run --openapi` would check it.
//
// The same seed gives the same body for the nth dynamic request to a
// route, whatever other routes were asked in between.
func (m *Mock) vary(rt *mockRoute, media *mockMedia) []byte {
	if m == nil || m.d == nil || media.schema == nil || !isJSON(media.name) {
		return nil
	}
	// The document's reader is not written for two requests at once, and
	// the count is what makes a run repeatable.
	m.mu.Lock()
	defer m.mu.Unlock()
	rt.calls++
	check := m.checker(media)
	if check == nil {
		return nil
	}
	for attempt := range dynamicAttempts {
		g := &generator{d: m.d, r: newRNG(m.Seed, rt.method+" "+rt.path, rt.calls, attempt)}
		v, ok := g.value(media.schema, 0)
		if !ok {
			return nil
		}
		body := renderBody(media.contentType, v)
		var instance any
		if body == nil || json.Unmarshal(body, &instance) != nil {
			return nil
		}
		if check.Validate(instance) == nil {
			return body
		}
	}
	return nil
}

// checker is the media type's schema as the response check reads it,
// compiled once; nil when it cannot be used.
func (m *Mock) checker(media *mockMedia) *jsonschema.Resolved {
	if media.compiled {
		return media.resolved
	}
	media.compiled = true
	conv := &converter{d: m.d}
	if m.responseDefs == nil {
		m.responseDefs = map[string]any{}
		for _, s := range m.d.entries(m.d.get(m.d.get(m.d.root, "components"), "schemas")) {
			m.responseDefs[s.key] = conv.schema(s.value, 0)
		}
	}
	resolved, err := resolveSchema(conv, media.schema, m.responseDefs)
	if err == nil {
		media.resolved = resolved
	}
	return media.resolved
}

// rng is SplitMix64. apic keeps its own so that a seed means the same
// bodies on every platform and after every Go release.
type rng struct{ s uint64 }

func newRNG(seed uint64, route string, call uint64, attempt int) *rng {
	h := fnv.New64a()
	_, _ = h.Write([]byte(route))
	r := &rng{s: seed ^ h.Sum64()}
	r.s = r.next() ^ call
	r.s = r.next() + uint64(attempt) //nolint:gosec // attempt counts up from 0
	return r
}

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// intn is a number from 0 up to, not including, n; 0 when n is not positive.
func (r *rng) intn(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return int64(r.next() % uint64(n)) //nolint:gosec // the remainder is below n, an int64
}

// float is a number from 0 up to, not including, 1.
func (r *rng) float() float64 { return float64(r.next()>>11) / (1 << 53) }

// oneIn reports true once in n times.
func (r *rng) oneIn(n int64) bool { return r.intn(n) == 0 }

// generator makes a value a schema allows, a different one each time.
// What a schema states outright it draws from: a const, an enum, and
// the examples of a string or number. A single example or default pins
// nothing, or every body would be the example again.
type generator struct {
	d *document
	r *rng
}

// value makes a value for a schema. ok is false only when nothing could
// be made.
func (g *generator) value(s *yaml.Node, depth int) (any, bool) {
	d := g.d
	s = d.resolve(s)
	if s == nil || depth > maxDynamicDepth {
		return nil, false
	}
	if n := d.getRaw(s, "const"); n != nil {
		return decode(n), true
	}
	if g.nullable(s) && g.r.oneIn(4) {
		return nil, true
	}
	if en := d.itemsRaw(d.getRaw(s, "enum")); len(en) > 0 {
		return decode(en[g.r.intn(int64(len(en)))]), true
	}
	typ := schemaType(d, s)
	props := d.entries(d.get(s, "properties"))
	if sub := d.items(d.get(s, "allOf")); len(sub) > 0 {
		if v, ok := g.allOf(s, sub, typ, props, depth); ok {
			return v, true
		}
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if sub := d.items(d.get(s, key)); len(sub) > 0 {
			return g.value(sub[g.r.intn(int64(len(sub)))], depth+1)
		}
	}
	if typ == "" && len(props) > 0 {
		typ = "object"
	}
	switch typ {
	case "object":
		return g.object(&orderedObject{}, s, props, depth), true
	case "array":
		return g.array(s, depth), true
	case "string":
		return g.text(s), true
	case "integer":
		return g.integer(s), true
	case "number":
		return g.number(s), true
	case "boolean":
		return g.r.oneIn(2), true
	case "null":
		return nil, true
	}
	return nil, false
}

// nullable reports a schema that allows null beside its type: OpenAPI
// 3.0's `nullable: true`, or "null" in a 3.1 type list.
func (g *generator) nullable(s *yaml.Node) bool {
	if boolean(g.d.getRaw(s, "nullable")) {
		return true
	}
	t := g.d.get(s, "type")
	if t == nil || t.Kind != yaml.SequenceNode {
		return false
	}
	types := g.d.items(t)
	for _, n := range types {
		if str(n) == "null" {
			return len(types) > 1
		}
	}
	return false
}

// allOf merges the branches as exampleFromAllOf does: object branches in
// order, then the properties declared beside them.
func (g *generator) allOf(s *yaml.Node, sub []*yaml.Node, typ string, props []kv, depth int) (any, bool) {
	merged := &orderedObject{}
	var scalar any
	object, found := false, false
	for _, branch := range sub {
		v, ok := g.value(branch, depth+1)
		if !ok {
			continue
		}
		if obj, isObj := v.(*orderedObject); isObj {
			for _, k := range obj.keys {
				merged.set(k, obj.vals[k])
			}
			object = true
		} else if !found {
			scalar, found = v, true
		}
	}
	if object || typ == "object" || len(props) > 0 {
		return g.object(merged, s, props, depth), true
	}
	return scalar, found
}

// object gives every required property a value and each optional one a
// value half the time, so a consumer meets the response with and without
// it. A write-only property is never in a response. Optional properties
// left out are put back, in order, until minProperties is met.
func (g *generator) object(obj *orderedObject, s *yaml.Node, props []kv, depth int) *orderedObject {
	d := g.d
	required := map[string]bool{}
	for _, n := range d.items(d.get(s, "required")) {
		required[str(n)] = true
	}
	var left []kv
	for _, p := range props {
		if boolean(d.get(p.value, "writeOnly")) {
			continue
		}
		if !required[p.key] && g.r.oneIn(2) {
			left = append(left, p)
			continue
		}
		g.property(obj, p, required[p.key], depth)
	}
	want, _ := number(d.get(s, "minProperties"))
	for _, p := range left {
		if float64(len(obj.keys)) >= want {
			break
		}
		g.property(obj, p, false, depth)
	}
	return obj
}

// property sets one property. A required one that nothing could be made
// for is null, as the example builder leaves it; an optional one is left out.
func (g *generator) property(obj *orderedObject, p kv, required bool, depth int) {
	v, ok := g.value(p.value, depth+1)
	if ok || required {
		obj.set(p.key, v)
	}
}

// array is a list of minItems to three more, and no more than maxItems,
// so an empty list, a list of one and a longer one all turn up.
func (g *generator) array(s *yaml.Node, depth int) []any {
	d := g.d
	out := []any{}
	items := d.get(s, "items")
	if items == nil {
		return out
	}
	lo, _ := number(d.get(s, "minItems"))
	hi := lo + 3
	if limit, ok := number(d.get(s, "maxItems")); ok && limit < hi {
		hi = math.Max(limit, lo)
	}
	n := int(lo) + int(g.r.intn(int64(hi-lo)+1))
	unique := boolean(d.get(s, "uniqueItems"))
	seen := map[string]bool{}
	for tries := 0; len(out) < n && tries < 4*n; tries++ {
		v, ok := g.value(items, depth+1)
		if !ok {
			break
		}
		if unique {
			key, _ := json.Marshal(concretize(v))
			if seen[string(key)] {
				continue
			}
			seen[string(key)] = true
		}
		out = append(out, v)
	}
	return out
}

// text is a string: one of the schema's examples when it lists them,
// text in the shape of its format, else letters and digits of a length
// minLength and maxLength allow. A string with a pattern keeps the value
// the example builder gives it, since nothing here writes to a pattern.
func (g *generator) text(s *yaml.Node) any {
	d := g.d
	format := str(d.get(s, "format"))
	if d.get(s, "pattern") != nil {
		if v, ok := d.declaredExample(s); ok {
			return v
		}
		return stringExample(format)
	}
	if v, ok := g.listed(s); ok {
		return v
	}
	if v, ok := g.formatted(format); ok {
		return v
	}
	lo, hasMin := number(d.get(s, "minLength"))
	hi, hasMax := number(d.get(s, "maxLength"))
	var length int64
	switch {
	case hasMin && g.r.oneIn(6):
		length = int64(lo) // the shortest it may be
	case hasMax && hi <= maxDynamicText && g.r.oneIn(6):
		length = int64(hi) // the longest
	default:
		// Up to 12 characters past the shortest. With no minLength that
		// is 1: an empty string is made only where the schema names 0.
		from := math.Max(lo, 1)
		if hasMin {
			from = lo
		}
		to := from + 12
		if hasMax {
			to = math.Min(to, hi)
			from = math.Min(from, hi)
		}
		length = int64(from) + g.r.intn(int64(to-from)+1)
	}
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b strings.Builder
	for range length {
		b.WriteByte(letters[g.r.intn(int64(len(letters)))])
	}
	return b.String()
}

// listed draws from a schema's `examples`, the list OpenAPI 3.1 gives a
// schema, for a string or a number.
func (g *generator) listed(s *yaml.Node) (any, bool) {
	ex := g.d.itemsRaw(g.d.getRaw(s, "examples"))
	if len(ex) == 0 {
		return nil, false
	}
	return decode(ex[g.r.intn(int64(len(ex)))]), true
}

// formatted is text in the shape of a string format. The names are under
// example.com and the addresses in the ranges kept for documentation, so
// nothing made here is somebody's.
func (g *generator) formatted(format string) (string, bool) {
	r := g.r
	// A moment in the ten years from 2020, to the second.
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(r.intn(10*365*24*3600)) * time.Second)
	switch format {
	case "uuid":
		a, b := r.next(), r.next()
		a = a&^0xf000 | 0x4000       // version 4
		b = b&^(0xc0<<56) | 0x80<<56 // RFC 4122 variant
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", a>>32, a>>16&0xffff, a&0xffff, b>>48, b&0xffffffffffff), true
	case "date-time":
		return at.Format(time.RFC3339), true
	case "date":
		return at.Format(time.DateOnly), true
	case "time":
		return at.Format("15:04:05Z07:00"), true
	case "email":
		return fmt.Sprintf("user-%d@example.com", 1+r.intn(9999)), true
	case "uri", "url":
		return fmt.Sprintf("https://example.com/%d", 1+r.intn(9999)), true
	case "hostname":
		return fmt.Sprintf("host-%d.example.com", 1+r.intn(9999)), true
	case "ipv4":
		return fmt.Sprintf("192.0.2.%d", 1+r.intn(254)), true
	case "ipv6":
		return fmt.Sprintf("2001:db8::%x", 1+r.intn(0xffff)), true
	case "byte":
		raw := binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, r.next()), r.next())
		return base64.StdEncoding.EncodeToString(raw[:6+r.intn(7)]), true
	}
	return "", false
}

// bounds reads a number's range: minimum and maximum, and an exclusive
// bound in either spelling (3.0's boolean beside the bound, 3.1's number).
// A side with no bound is a thousand away from the other, or 0 to 1000.
type bounds struct {
	lo, hi         float64
	loSet, hiSet   bool // the schema states the bound, so it is worth reaching
	openLo, openHi bool // the bound itself is not allowed
	step           float64
}

func (g *generator) bounds(s *yaml.Node) bounds {
	d := g.d
	var b bounds
	b.lo, b.loSet = number(d.get(s, "minimum"))
	b.hi, b.hiSet = number(d.get(s, "maximum"))
	if n := d.get(s, "exclusiveMinimum"); n != nil {
		if v, ok := number(n); ok && (!b.loSet || v >= b.lo) {
			b.lo, b.loSet, b.openLo = v, true, true
		} else if !ok {
			b.openLo = boolean(n) && b.loSet
		}
	}
	if n := d.get(s, "exclusiveMaximum"); n != nil {
		if v, ok := number(n); ok && (!b.hiSet || v <= b.hi) {
			b.hi, b.hiSet, b.openHi = v, true, true
		} else if !ok {
			b.openHi = boolean(n) && b.hiSet
		}
	}
	switch {
	case !b.loSet && !b.hiSet:
		b.lo, b.hi = 0, 1000
	case !b.hiSet:
		b.hi = b.lo + 1000
	case !b.loSet:
		b.lo = b.hi - 1000
	}
	if v, ok := number(d.get(s, "multipleOf")); ok && v > 0 {
		b.step = v
	}
	return b
}

// integer is a whole number in the schema's range, on its multipleOf,
// and one time in six at each bound the schema states.
func (g *generator) integer(s *yaml.Node) any {
	if v, ok := g.listed(s); ok {
		return v
	}
	b := g.bounds(s)
	step := math.Max(math.Round(b.step), 1)
	const safe = 1 << 53 // beyond it a float64 no longer counts in ones
	lo := math.Ceil(math.Max(b.lo, -safe) / step)
	hi := math.Floor(math.Min(b.hi, safe) / step)
	if b.openLo && lo*step == b.lo {
		lo++
	}
	if b.openHi && hi*step == b.hi {
		hi--
	}
	return int64(g.steps(lo, hi, b) * step)
}

// steps picks a whole number from lo to hi, the first and last a schema
// allows: one time in six each end the schema states, else any of them.
func (g *generator) steps(lo, hi float64, b bounds) float64 {
	switch {
	case hi <= lo:
		return lo
	case b.loSet && g.r.oneIn(6):
		return lo
	case b.hiSet && g.r.oneIn(6):
		return hi
	}
	return lo + float64(g.r.intn(int64(math.Min(hi-lo, 1<<53))+1))
}

// number is a number in the schema's range: on its multipleOf when it
// has one, else to two decimal places, and one time in six at each bound
// the schema states and allows.
func (g *generator) number(s *yaml.Node) any {
	if v, ok := g.listed(s); ok {
		return v
	}
	b := g.bounds(s)
	if b.step > 0 {
		lo, hi := math.Ceil(b.lo/b.step), math.Floor(b.hi/b.step)
		if b.openLo && lo*b.step == b.lo {
			lo++
		}
		if b.openHi && hi*b.step == b.hi {
			hi--
		}
		return round(g.steps(lo, hi, b)*b.step, decimals(b.step))
	}
	switch {
	case b.loSet && !b.openLo && g.r.oneIn(6):
		return b.lo
	case b.hiSet && !b.openHi && g.r.oneIn(6):
		return b.hi
	}
	v := b.lo + g.r.float()*(b.hi-b.lo)
	if short := round(v, 2); short > b.lo && short < b.hi {
		return short
	}
	if v > b.lo && v < b.hi {
		return v
	}
	return b.lo + (b.hi-b.lo)/2 // a range too narrow to land in by chance
}

// number reads a schema keyword that holds a number.
func number(n *yaml.Node) (float64, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() == "!!bool" {
		return 0, false
	}
	v, err := strconv.ParseFloat(n.Value, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// decimals is how many places a step such as 0.01 is written to.
func decimals(step float64) int {
	text := strconv.FormatFloat(step, 'f', -1, 64)
	if i := strings.IndexByte(text, '.'); i >= 0 {
		return len(text) - i - 1
	}
	return 0
}

// round is v to a number of decimal places, so that 3 steps of 0.1 are
// 0.3 and not 0.30000000000000004.
func round(v float64, places int) float64 {
	text := strconv.FormatFloat(v, 'f', places, 64)
	out, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return v
	}
	return out
}
