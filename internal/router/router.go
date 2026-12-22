// Package router is the route table of the engine: it matches a method and a
// raw request path to a handler, and says why when it cannot (ADR 0018).
//
// The syntax is http.ServeMux's, and so is the rule for two patterns that
// both match a request: the more specific one wins, and two where neither is
// are refused at Add, naming a path both match. The conflict check is
// ServeMux's algorithm (compare methods, compare paths, combine), so a table
// ServeMux accepts is accepted here and picks the same pattern for the same
// request; router_test.go holds that as a cross-check and lists every
// deliberate difference.
//
// What differs, on purpose: matching is on raw segments (%2F stays inside one
// segment, decoding is the caller's); no request is ever redirected, so
// "/users" and "/users/" are two paths and a path that is not normalised
// ("//", "/./", "/../", a trailing "/." or "/..") is BadPath, which the
// caller answers 400; there are no host patterns; and a method-less pattern
// exists only to mount a slow path (ADR 0019).
//
// The table is one segment trie. A literal child is tried before the {name}
// child, which is tried before a rest wildcard, and a branch that dead-ends
// is backtracked, which is what "more specific wins" means once conflicts
// are refused. Methods are not a level of the trie: a leaf holds one entry
// per method, and Lookup runs up to three passes over the same trie (the
// method, then GET for a HEAD, then the method-less mounts), the order
// ServeMux uses, so an explicit HEAD route wins over the GET one and a
// method-specific pattern wins over a mount whatever their paths.
//
// Lookup allocates nothing after Freeze: the walk is recursion over the
// caller's byte slice, the captured values are sub-slices of it, and every
// Allow value is precomputed for each set of methods (at most
// maxMethods distinct ones, so at most 4096 strings).
package router

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// MaxParams is the most wildcards one pattern may have.
const MaxParams = 16

// maxMethods bounds the distinct methods in one table to a uint64 bitmask.
const maxMethods = 64

// stdMethodIdx maps the nine standard HTTP methods to 0..8 in O(1), or -1 for custom methods.
func stdMethodIdx(m []byte) int {
	switch string(m) {
	case "GET":
		return 0
	case "HEAD":
		return 1
	case "POST":
		return 2
	case "PUT":
		return 3
	case "DELETE":
		return 4
	case "PATCH":
		return 5
	case "OPTIONS":
		return 6
	case "CONNECT":
		return 7
	case "TRACE":
		return 8
	}
	return -1
}

// Params holds the raw (still percent-encoded) path segments a match
// captured, in pattern order. The engine owns one per connection and reuses
// it; Lookup fills it without allocating. A {rest...} value is the whole
// remainder after the slash, slashes included.
type Params struct {
	Names  []string          // shared, immutable slice from the matched entry (set at Add time)
	Values [MaxParams][]byte // slices of the path passed to Lookup
	N      int
}

// Result is what Lookup found.
type Result int

const (
	Found Result = iota
	NotFound
	MethodNotAllowed
	BadPath
)

type entry[H any] struct {
	method  string
	mi      int // index into Router.methods, -1 for a method-less mount
	pattern string
	where   string
	segs    []seg
	names   []string
	h       H
}

type lit[H any] struct {
	text string
	node *node[H]
}

// litMapThreshold switches a node's literal child lookup from a linear slice scan to a map
// once it holds more than 8 literal children.
const litMapThreshold = 8

type node[H any] struct {
	lits         []lit[H]
	litMap       map[string]*node[H] // populated when len(lits) > litMapThreshold
	single       *node[H]
	entries      []*entry[H] // patterns ending exactly here
	rest         []*entry[H] // patterns whose last segment is a rest wildcard here
	byMethod     []*entry[H] // O(1) method index -> entry for entries
	mount        *entry[H]   // method-less mount entry (mi == -1) for entries
	entryMask    uint64      // bitmask of methods in entries
	restByMethod []*entry[H] // O(1) method index -> entry for rest
	restMount    *entry[H]   // method-less mount entry (mi == -1) for rest
	restMask     uint64      // bitmask of methods in rest
}

func (n *node[H]) findLit(text string) *node[H] {
	if n.litMap != nil {
		return n.litMap[text]
	}
	for i := range n.lits {
		if n.lits[i].text == text {
			return n.lits[i].node
		}
	}
	return nil
}

func (n *node[H]) findLitBytes(seg []byte) *node[H] {
	if n.litMap != nil {
		return n.litMap[string(seg)]
	}
	for i := range n.lits {
		if n.lits[i].text == string(seg) {
			return n.lits[i].node
		}
	}
	return nil
}

func (n *node[H]) addLit(text string) *node[H] {
	if next := n.findLit(text); next != nil {
		return next
	}
	next := &node[H]{}
	n.lits = append(n.lits, lit[H]{text, next})
	if n.litMap != nil {
		n.litMap[text] = next
	} else if len(n.lits) > litMapThreshold {
		m := make(map[string]*node[H], len(n.lits)*2)
		for _, l := range n.lits {
			m[l.text] = l.node
		}
		n.litMap = m
	}
	return next
}

// Router is the route table, generic over the handler type.
type Router[H any] struct {
	root      *node[H]
	all       []*entry[H]
	methods   []string
	stdSlot   [9]int // O(1) index into methods for the 9 standard methods (-1 if unregistered)
	hasMounts bool   // true if any method-less mount (method == "") was registered
	frozen    bool
	allow     map[uint64]string // Allow headers for every reachable method set; built at Freeze
}

// New returns an empty table.
func New[H any]() *Router[H] {
	return &Router[H]{
		root:    &node[H]{},
		stdSlot: [9]int{-1, -1, -1, -1, -1, -1, -1, -1, -1},
	}
}

type parsedPattern struct {
	segs  []seg
	names []string
}

var patternCache sync.Map // string -> parsedPattern (only valid patterns)

func cachedParsePattern(pattern string) ([]seg, []string, error) {
	if v, ok := patternCache.Load(pattern); ok {
		p := v.(parsedPattern)
		return p.segs, p.names, nil
	}
	segs, names, err := parsePattern(pattern)
	if err != nil {
		return nil, nil, err
	}
	patternCache.Store(pattern, parsedPattern{segs: segs, names: names})
	return segs, names, nil
}

// checkMethod refuses a method that is not a token, and a standard method that is not in upper
// case: a method is case-sensitive, so "get" is a method no client sends.
func checkMethod(method, where string) error {
	if !validMethod(method) {
		return fmt.Errorf("invalid method %q registered at %s: a method is a token", method, where)
	}
	if up := strings.ToUpper(method); up != method && stdMethodIdx([]byte(up)) >= 0 {
		return fmt.Errorf("invalid method %q registered at %s: a method is case-sensitive and clients send this one as %q, so the route answers nobody: write %q", method, where, up, up)
	}
	return nil
}

// CheckPattern validates method and pattern as Add does, without allocating a route table.
func CheckPattern(method, pattern, where string) error {
	if err := checkMethod(method, where); err != nil {
		return err
	}
	if _, _, err := cachedParsePattern(pattern); err != nil {
		return fmt.Errorf("invalid pattern %q registered at %s: %v", pattern, where, err)
	}
	return nil
}

// Add registers pattern for method. method is a token like "GET"; "" means a
// method-less mount (only for the slow path, ADR 0018/0019). where is the
// caller's file:line, used in messages. An error is a Registration mistake;
// the caller turns it into the panic. Add after Freeze panics (ADR 0048).
func (r *Router[H]) Add(method, pattern string, h H, where string) error {
	if r.frozen {
		panic(fmt.Sprintf("route %s registered at %s after the app started serving: routes can be added only before it does", display(method, pattern), where))
	}
	if err := checkMethod(method, where); err != nil {
		return err
	}
	segs, names, err := cachedParsePattern(pattern)
	if err != nil {
		return fmt.Errorf("invalid pattern %q registered at %s: %v", pattern, where, err)
	}
	if err := r.checkNode(r.root, method, pattern, where, segs, 0); err != nil {
		return err
	}
	e := &entry[H]{method: method, pattern: pattern, where: where, segs: segs, names: names, h: h}
	e.mi = -1
	if method != "" {
		for i, m := range r.methods {
			if m == method {
				e.mi = i
			}
		}
		if e.mi < 0 {
			if len(r.methods) == maxMethods {
				return fmt.Errorf("pattern %q registered at %s: more than %d distinct methods in one table", display(method, pattern), where, maxMethods)
			}
			r.methods = append(r.methods, method)
			e.mi = len(r.methods) - 1
			if si := stdMethodIdx([]byte(method)); si >= 0 {
				r.stdSlot[si] = e.mi
			}
		}
	}
	if method == "" {
		r.hasMounts = true
	}
	r.all = append(r.all, e)
	n := r.root
	for _, s := range segs {
		switch s.kind {
		case segMulti:
			n.rest = append(n.rest, e)
			if e.mi < 0 {
				n.restMount = e
			} else {
				if e.mi >= len(n.restByMethod) {
					grown := make([]*entry[H], e.mi+1)
					copy(grown, n.restByMethod)
					n.restByMethod = grown
				}
				n.restByMethod[e.mi] = e
				n.restMask |= uint64(1) << e.mi
			}
			return nil
		case segSingle:
			if n.single == nil {
				n.single = &node[H]{}
			}
			n = n.single
		default:
			n = n.addLit(s.text)
		}
	}
	n.entries = append(n.entries, e)
	if e.mi < 0 {
		n.mount = e
	} else {
		if e.mi >= len(n.byMethod) {
			grown := make([]*entry[H], e.mi+1)
			copy(grown, n.byMethod)
			n.byMethod = grown
		}
		n.byMethod[e.mi] = e
		n.entryMask |= uint64(1) << e.mi
	}
	return nil
}

func (r *Router[H]) checkEntry(o *entry[H], method, pattern, where string, segs []seg) error {
	mr := compareMethods(method, o.method)
	if mr == relDisjoint {
		return nil
	}
	pr := comparePaths(segs, o.segs)
	switch combine(mr, pr) {
	case relEqual:
		return fmt.Errorf("pattern %q (registered at %s) conflicts with pattern %q (registered at %s): they match the same requests",
			display(method, pattern), where, display(o.method, o.pattern), o.where)
	case relOverlap:
		ex := overlapExample(segs, o.segs)
		return fmt.Errorf("pattern %q (registered at %s) conflicts with pattern %q (registered at %s): both match %q, and neither is more specific",
			display(method, pattern), where, display(o.method, o.pattern), o.where, display(moreSpecificMethod(method, o.method), ex))
	}
	return nil
}

func (r *Router[H]) checkSubtree(n *node[H], method, pattern, where string, segs []seg) error {
	for _, o := range n.entries {
		if err := r.checkEntry(o, method, pattern, where, segs); err != nil {
			return err
		}
	}
	for _, o := range n.rest {
		if err := r.checkEntry(o, method, pattern, where, segs); err != nil {
			return err
		}
	}
	if n.single != nil {
		if err := r.checkSubtree(n.single, method, pattern, where, segs); err != nil {
			return err
		}
	}
	for _, l := range n.lits {
		if err := r.checkSubtree(l.node, method, pattern, where, segs); err != nil {
			return err
		}
	}
	return nil
}

func (r *Router[H]) checkNode(n *node[H], method, pattern, where string, segs []seg, i int) error {
	for _, o := range n.rest {
		if err := r.checkEntry(o, method, pattern, where, segs); err != nil {
			return err
		}
	}
	if i == len(segs) {
		for _, o := range n.entries {
			if err := r.checkEntry(o, method, pattern, where, segs); err != nil {
				return err
			}
		}
		return nil
	}
	s := segs[i]
	switch s.kind {
	case segMulti:
		return r.checkSubtree(n, method, pattern, where, segs)
	case segSingle:
		if n.single != nil {
			if err := r.checkNode(n.single, method, pattern, where, segs, i+1); err != nil {
				return err
			}
		}
		for _, l := range n.lits {
			if l.text == "" {
				continue
			}
			if err := r.checkNode(l.node, method, pattern, where, segs, i+1); err != nil {
				return err
			}
		}
		return nil
	default:
		if child := n.findLit(s.text); child != nil {
			if err := r.checkNode(child, method, pattern, where, segs, i+1); err != nil {
				return err
			}
		}
		if s.text != "" && n.single != nil {
			if err := r.checkNode(n.single, method, pattern, where, segs, i+1); err != nil {
				return err
			}
		}
		return nil
	}
}

// moreSpecificMethod picks the method to show in an example request: the one
// that is not the fallback of the other.
func moreSpecificMethod(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case a == "GET" && b == "HEAD":
		return b
	}
	return a
}

func display(method, s string) string {
	if method == "" {
		return s
	}
	return method + " " + s
}

// Freeze ends registration and precomputes the Allow value for every reachable method set in
// the trie. Call it once when the app starts serving; Add after it panics (ADR 0048).
func (r *Router[H]) Freeze() {
	if r.frozen {
		return
	}
	r.frozen = true
	r.allow = map[uint64]string{}
	r.collectAllow(r.root, nil, 0)
}

// collectAllow walks the trie and precomputes Allow strings only for method combinations that
// can actually be produced by a path match (including literal + wildcard overlays).
func (r *Router[H]) collectAllow(n *node[H], overlays []*node[H], inherited uint64) {
	addMask := func(mask uint64) {
		if mask != 0 {
			if _, ok := r.allow[mask]; !ok {
				r.allow[mask] = r.buildAllow(mask)
			}
		}
	}
	restMask := inherited | entriesMask(n.rest)
	for _, o := range overlays {
		restMask |= entriesMask(o.rest)
	}
	addMask(restMask)
	leafMask := restMask | entriesMask(n.entries)
	for _, o := range overlays {
		leafMask |= entriesMask(o.entries)
	}
	addMask(leafMask)
	for _, l := range n.lits {
		var nextOverlays []*node[H]
		if n.single != nil {
			nextOverlays = append(nextOverlays, n.single)
		}
		for _, o := range overlays {
			if child := o.findLit(l.text); child != nil {
				nextOverlays = append(nextOverlays, child)
			}
			if o.single != nil {
				nextOverlays = append(nextOverlays, o.single)
			}
		}
		r.collectAllow(l.node, nextOverlays, restMask)
	}
	if n.single != nil {
		var nextOverlays []*node[H]
		for _, o := range overlays {
			if o.single != nil {
				nextOverlays = append(nextOverlays, o.single)
			}
		}
		r.collectAllow(n.single, nextOverlays, restMask)
	}
}

func entriesMask[H any](es []*entry[H]) uint64 {
	var mask uint64
	for _, e := range es {
		if e.mi >= 0 {
			mask |= uint64(1) << e.mi
		}
	}
	return mask
}

// buildAllow is sorted and comma separated, and names HEAD whenever it
// names GET, because a GET route answers HEAD.
func (r *Router[H]) buildAllow(mask uint64) string {
	var names []string
	hasHead := false
	for i, m := range r.methods {
		if mask&(uint64(1)<<i) != 0 {
			names = append(names, m)
			hasHead = hasHead || m == "HEAD"
		}
	}
	for _, m := range names {
		if m == "GET" && !hasHead {
			names = append(names, "HEAD")
			break
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// Lookup matches method and the raw request path. It never allocates once the
// router is frozen. On MethodNotAllowed, allow is the Allow header value. On
// BadPath the path was not normalised and the caller answers 400 (ADR 0018).
// The path is as given, without the query.
func (r *Router[H]) Lookup(method, rawPath []byte, p *Params) (h H, res Result, allow string) {
	p.N = 0
	p.Names = nil
	if len(rawPath) == 0 || rawPath[0] != '/' {
		return h, NotFound, ""
	}
	mi := -2 // a method nobody registered matches only mounts
	si := stdMethodIdx(method)
	if si >= 0 {
		if slot := r.stdSlot[si]; slot >= 0 {
			mi = slot
		}
	} else {
		for i, m := range r.methods {
			if m == string(method) {
				mi = i
				break // each method is registered once
			}
		}
	}
	m := matcher[H]{p: p}
	if mi >= 0 {
		m.want = mi
		if e := m.walk(r.root, rawPath, 1, 0); e != nil {
			p.N = len(e.names)
			p.Names = e.names
			return e.h, Found, ""
		}
		if m.badPath {
			return h, BadPath, ""
		}
	}
	// If the fast fused pass did not match, validate the entire path once before fallback/404/405
	// so BadPath always wins over NotFound, MethodNotAllowed, or a fallback match.
	if !normalised(rawPath) {
		return h, BadPath, ""
	}
	if si == 1 && r.stdSlot[0] >= 0 { // HEAD falls back to GET
		m.want = r.stdSlot[0]
		if e := m.walkClean(r.root, rawPath, 1, 0); e != nil {
			p.N = len(e.names)
			p.Names = e.names
			return e.h, Found, ""
		}
	}
	if r.hasMounts {
		m.want = -1
		if e := m.walkClean(r.root, rawPath, 1, 0); e != nil {
			p.N = len(e.names)
			p.Names = e.names
			return e.h, Found, ""
		}
	}
	m.want = collectAll
	m.walkClean(r.root, rawPath, 1, 0)
	p.N = 0
	p.Names = nil
	if m.mask == 0 {
		return h, NotFound, ""
	}
	if s, ok := r.allow[m.mask]; ok {
		return h, MethodNotAllowed, s
	}
	return h, MethodNotAllowed, r.buildAllow(m.mask) // before Freeze only (tests)
}

// normalised reports whether the path has no empty segment but a last one
// (a trailing slash is a path of its own) and no "." or ".." segment.
func normalised(p []byte) bool {
	return normalisedFrom(p, 1)
}

func normalisedFrom(p []byte, s int) bool {
	for s <= len(p) {
		e := s
		for e < len(p) && p[e] != '/' {
			e++
		}
		switch e - s {
		case 0:
			if e != len(p) {
				return false
			}
		case 1:
			if p[s] == '.' {
				return false
			}
		case 2:
			if p[s] == '.' && p[s+1] == '.' {
				return false
			}
		}
		s = e + 1
	}
	return true
}

const collectAll = -3

// matcher is the state of one Lookup pass. want is a method index, -1 for
// mounts, or collectAll to gather the methods of every pattern the path
// matches (the 405 pass).
type matcher[H any] struct {
	p       *Params
	want    int
	mask    uint64
	badPath bool
}

// walk matches the segment of path starting at i and below while checking path normalisation in
// the same pass.
func (m *matcher[H]) walk(n *node[H], path []byte, i, depth int) *entry[H] {
	j := i
	for j < len(path) && path[j] != '/' {
		j++
	}
	segLen := j - i
	last := j == len(path)
	if segLen == 0 {
		if !last {
			m.badPath = true
			return nil
		}
	} else if path[i] == '.' && (segLen == 1 || (segLen == 2 && path[i+1] == '.')) {
		m.badPath = true
		return nil
	}
	seg := path[i:j]
	if child := n.findLitBytes(seg); child != nil {
		if e := m.visit(child, path, j+1, depth, last); e != nil {
			return e
		}
		if m.badPath {
			return nil
		}
	}
	if n.single != nil && segLen > 0 {
		m.p.Values[depth] = seg
		if e := m.visit(n.single, path, j+1, depth+1, last); e != nil {
			return e
		}
		if m.badPath {
			return nil
		}
	}
	if len(n.rest) > 0 {
		if e := m.pick(n.restByMethod, n.restMount, n.restMask); e != nil {
			if !last && !normalisedFrom(path, j+1) {
				m.badPath = true
				return nil
			}
			if depth < MaxParams { // an anonymous rest after 16 wildcards captures nothing
				m.p.Values[depth] = path[i:]
			}
			return e
		}
	}
	return nil
}

func (m *matcher[H]) visit(c *node[H], path []byte, next, depth int, last bool) *entry[H] {
	if last {
		return m.pick(c.byMethod, c.mount, c.entryMask)
	}
	return m.walk(c, path, next, depth)
}

// walkClean walks a path already validated by normalised(rawPath) for HEAD fallback, mounts, and 405.
func (m *matcher[H]) walkClean(n *node[H], path []byte, i, depth int) *entry[H] {
	j := i
	for j < len(path) && path[j] != '/' {
		j++
	}
	seg := path[i:j]
	last := j == len(path)
	if child := n.findLitBytes(seg); child != nil {
		if e := m.visitClean(child, path, j+1, depth, last); e != nil {
			return e
		}
	}
	if n.single != nil && len(seg) > 0 {
		m.p.Values[depth] = seg
		if e := m.visitClean(n.single, path, j+1, depth+1, last); e != nil {
			return e
		}
	}
	if len(n.rest) > 0 {
		if depth < MaxParams {
			m.p.Values[depth] = path[i:]
		}
		if e := m.pick(n.restByMethod, n.restMount, n.restMask); e != nil {
			return e
		}
	}
	return nil
}

func (m *matcher[H]) visitClean(c *node[H], path []byte, next, depth int, last bool) *entry[H] {
	if last {
		return m.pick(c.byMethod, c.mount, c.entryMask)
	}
	return m.walkClean(c, path, next, depth)
}

func (m *matcher[H]) pick(byMethod []*entry[H], mount *entry[H], mask uint64) *entry[H] {
	if m.want == collectAll {
		m.mask |= mask
		return nil
	}
	if m.want < 0 {
		return mount
	}
	if m.want < len(byMethod) {
		return byMethod[m.want]
	}
	return nil
}

// Each calls fn for every pattern added, in the order added: the method ("" for a mount), the
// pattern as written, and its handler. The framework reads it once, when the app starts serving
// (a static route's fallback learns which paths other routes own, ADR 0065).
func (r *Router[H]) Each(fn func(method, pattern string, h H)) {
	for _, e := range r.all {
		fn(e.method, e.pattern, e.h)
	}
}
