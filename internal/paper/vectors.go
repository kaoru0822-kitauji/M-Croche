package paper

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type VectorCurve struct {
	ID     string       `json:"id"`
	Stream int          `json:"stream_obj"`
	Source string       `json:"source,omitempty"`
	Color  [3]float64   `json:"rgb"`
	Count  int          `json:"point_count"`
	XMin   float64      `json:"x_min"`
	XMax   float64      `json:"x_max"`
	YMin   float64      `json:"y_min"`
	YMax   float64      `json:"y_max"`
	Points [][2]float64 `json:"points,omitempty"`
}

type VectorStream struct {
	Object     int           `json:"stream_obj"`
	Source     string        `json:"source,omitempty"`
	BBox       []float64     `json:"bbox,omitempty"`
	GridX      []float64     `json:"grid_x,omitempty"`
	GridY      []float64     `json:"grid_y,omitempty"`
	StepX      float64       `json:"step_x,omitempty"`
	StepY      float64       `json:"step_y,omitempty"`
	WhiteBoxes int           `json:"white_boxes,omitempty"`
	Curves     []VectorCurve `json:"curves"`
}

type PageVectors struct {
	Page    int            `json:"page"`
	File    string         `json:"sandbox_file,omitempty"`
	Streams []VectorStream `json:"streams"`
}

type HiddenSpan struct {
	Page   int    `json:"page"`
	Reason string `json:"reason"`
	Text   string `json:"text"`
}

func (pv PageVectors) Summary() PageVectors {
	out := PageVectors{Page: pv.Page, File: pv.File, Streams: make([]VectorStream, len(pv.Streams))}
	for i, st := range pv.Streams {
		st.Curves = slices.Clone(st.Curves)
		for j := range st.Curves {
			st.Curves[j].Points = nil
		}
		out.Streams[i] = st
	}
	return out
}

var (
	objPattern   = regexp.MustCompile(`(?s)(?:^|[\r\n\s])(\d+)\s+\d+\s+obj\b(.*?)endobj`)
	streamBodyRe = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\n?endstream`)
	refPattern   = regexp.MustCompile(`(\d+)\s+\d+\s+R\b`)
	typePageRe   = regexp.MustCompile(`/Type\s*/Page\b`)
	typePagesRe  = regexp.MustCompile(`/Type\s*/Pages\b`)
	typeCatRe    = regexp.MustCompile(`/Type\s*/Catalog\b`)
	typeObjStmRe = regexp.MustCompile(`/Type\s*/ObjStm\b`)
	subtypeFrmRe = regexp.MustCompile(`/Subtype\s*/Form\b`)
	flateRe      = regexp.MustCompile(`/FlateDecode\b`)
	pagesRefRe   = regexp.MustCompile(`/Pages\s+(\d+)\s+\d+\s+R\b`)
	kidsRe       = regexp.MustCompile(`(?s)/Kids\s*\[(.*?)\]`)
	contentsARe  = regexp.MustCompile(`(?s)/Contents\s*\[(.*?)\]`)
	contentsRRe  = regexp.MustCompile(`/Contents\s+(\d+)\s+\d+\s+R\b`)
	resRefRe     = regexp.MustCompile(`/Resources\s+(\d+)\s+\d+\s+R\b`)
	xobjRefRe    = regexp.MustCompile(`/XObject\s+(\d+)\s+\d+\s+R\b`)
	namedRefRe   = regexp.MustCompile(`(/[^\s/<>\[\]()%]+)\s+(\d+)\s+\d+\s+R\b`)
	matrixRe     = regexp.MustCompile(`/Matrix\s*\[([^\]]+)\]`)
	ptexFileRe   = regexp.MustCompile(`/PTEX\.FileName\s*\(([^)]+)\)`)
	bboxRe       = regexp.MustCompile(`/BBox\s*\[\s*([+-]?[\d.]+)\s+([+-]?[\d.]+)\s+([+-]?[\d.]+)\s+([+-]?[\d.]+)\s*\]`)
	firstRe      = regexp.MustCompile(`/First\s+(\d+)`)
	nCountRe     = regexp.MustCompile(`/N\s+(\d+)`)
)

func parsePDFObjects(data []byte) map[int][]byte {
	objs := map[int][]byte{}
	for _, m := range objPattern.FindAllSubmatch(data, -1) {
		id, err := strconv.Atoi(string(m[1]))
		if err != nil {
			continue
		}
		objs[id] = m[2]
	}
	// Expand PDF 1.5+ compressed object streams (/Type /ObjStm) so page trees
	// and resource dictionaries inside ObjStm remain addressable.
	var stmIDs []int
	for id, body := range objs {
		if typeObjStmRe.Match(body) {
			stmIDs = append(stmIDs, id)
		}
	}
	for _, id := range stmIDs {
		body := objs[id]
		_, raw, ok := decodePDFStream(body)
		if !ok {
			continue
		}
		fm := firstRe.FindSubmatch(body)
		nm := nCountRe.FindSubmatch(body)
		if fm == nil || nm == nil {
			continue
		}
		first, _ := strconv.Atoi(string(fm[1]))
		count, _ := strconv.Atoi(string(nm[1]))
		if first <= 0 || first > len(raw) || count <= 0 {
			continue
		}
		fields := strings.Fields(string(raw[:first]))
		if len(fields) < count*2 {
			continue
		}
		type entry struct{ id, off int }
		entries := make([]entry, 0, count)
		for i := 0; i < count; i++ {
			oid, err1 := strconv.Atoi(fields[2*i])
			off, err2 := strconv.Atoi(fields[2*i+1])
			if err1 == nil && err2 == nil {
				entries = append(entries, entry{oid, off})
			}
		}
		for i, e := range entries {
			start := first + e.off
			end := len(raw)
			if i+1 < len(entries) {
				end = first + entries[i+1].off
			}
			if start >= first && start < end && end <= len(raw) {
				if _, exists := objs[e.id]; !exists {
					objs[e.id] = raw[start:end]
				}
			}
		}
	}
	return objs
}

func decodePDFStream(body []byte) ([]byte, []byte, bool) {
	m := streamBodyRe.FindSubmatchIndex(body)
	if m == nil {
		return nil, nil, false
	}
	header := body[:m[0]]
	raw := body[m[2]:m[3]]
	if !flateRe.Match(header) {
		return header, raw, true
	}
	r, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, false
	}
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, 16<<20))
	if err != nil && len(out) == 0 {
		return nil, nil, false
	}
	return header, out, true
}

func orderedPageObjects(objs map[int][]byte) []int {
	var root int
	for _, body := range objs {
		if typeCatRe.Match(body) {
			if m := pagesRefRe.FindSubmatch(body); m != nil {
				root, _ = strconv.Atoi(string(m[1]))
				break
			}
		}
	}
	if root > 0 {
		seen := map[int]bool{}
		var pages []int
		var walk func(int, int)
		walk = func(id, depth int) {
			if seen[id] || depth > 32 {
				return
			}
			seen[id] = true
			body := objs[id]
			if typePageRe.Match(body) && !typePagesRe.Match(body) {
				pages = append(pages, id)
				return
			}
			if km := kidsRe.FindSubmatch(body); km != nil {
				for _, ref := range refPattern.FindAllSubmatch(km[1], -1) {
					cid, _ := strconv.Atoi(string(ref[1]))
					walk(cid, depth+1)
				}
			}
		}
		walk(root, 0)
		if len(pages) > 0 {
			return pages
		}
	}
	var pages []int
	for id, body := range objs {
		if typePageRe.Match(body) && !typePagesRe.Match(body) {
			pages = append(pages, id)
		}
	}
	slices.Sort(pages)
	return pages
}

// extractDictSlice returns the balanced << ... >> dictionary immediately
// following key inside body, handling nested dictionaries.
func extractDictSlice(body []byte, key string) []byte {
	idx := bytes.Index(body, []byte(key))
	if idx < 0 {
		return nil
	}
	rest := body[idx+len(key):]
	start := bytes.Index(rest, []byte("<<"))
	if start < 0 || start > 64 {
		return nil
	}
	depth := 0
	for i := start; i+1 < len(rest); i++ {
		if rest[i] == '<' && rest[i+1] == '<' {
			depth++
			i++
		} else if rest[i] == '>' && rest[i+1] == '>' {
			depth--
			i++
			if depth == 0 {
				return rest[start : i+1]
			}
		}
	}
	return nil
}

type rawStream struct {
	obj    int
	source string
	bbox   []float64
	data   []byte
}

func pageContents(page []byte) []int {
	var ids []int
	if m := contentsARe.FindSubmatch(page); m != nil {
		for _, ref := range refPattern.FindAllSubmatch(m[1], -1) {
			id, _ := strconv.Atoi(string(ref[1]))
			ids = append(ids, id)
		}
	} else if m := contentsRRe.FindSubmatch(page); m != nil {
		id, _ := strconv.Atoi(string(m[1]))
		ids = append(ids, id)
	}
	return ids
}

func xObjectDict(objs map[int][]byte, dict []byte) []byte {
	res := dict
	if m := resRefRe.FindSubmatch(dict); m != nil {
		rid, _ := strconv.Atoi(string(m[1]))
		res = objs[rid]
	} else if sub := extractDictSlice(dict, "/Resources"); sub != nil {
		res = sub
	}
	if m := xobjRefRe.FindSubmatch(res); m != nil {
		xid, _ := strconv.Atoi(string(m[1]))
		return objs[xid]
	}
	return extractDictSlice(res, "/XObject")
}

func collectPageStreams(objs map[int][]byte, pageID int) []rawStream {
	pageBody := objs[pageID]
	var out []rawStream
	seen := map[int]bool{}
	for _, oid := range pageContents(pageBody) {
		if seen[oid] {
			continue
		}
		seen[oid] = true
		if _, raw, ok := decodePDFStream(objs[oid]); ok {
			out = append(out, rawStream{obj: oid, data: raw})
		}
	}

	var walkResources func([]byte, int)
	walkResources = func(dict []byte, depth int) {
		if len(dict) == 0 || depth > 8 {
			return
		}
		xobj := xObjectDict(objs, dict)
		for _, ref := range refPattern.FindAllSubmatch(xobj, -1) {
			xid, _ := strconv.Atoi(string(ref[1]))
			if seen[xid] {
				continue
			}
			body := objs[xid]
			if !subtypeFrmRe.Match(body) {
				continue
			}
			seen[xid] = true
			var src string
			if fm := ptexFileRe.FindSubmatch(body); fm != nil {
				src = string(fm[1])
			}
			var bbox []float64
			if bm := bboxRe.FindSubmatch(body); bm != nil {
				for k := 1; k <= 4; k++ {
					v, _ := strconv.ParseFloat(string(bm[k]), 64)
					bbox = append(bbox, v)
				}
			}
			header, raw, ok := decodePDFStream(body)
			if ok {
				out = append(out, rawStream{obj: xid, source: src, bbox: bbox, data: raw})
			}
			// Recurse into nested Form XObjects (e.g., subfigures).
			walkResources(header, depth+1)
		}
	}
	walkResources(pageBody, 0)
	return out
}

// nextPDFToken tokenizes a PDF content stream preserving literal strings,
// arrays, names, numbers, and operators.
func tokenizePDF(data []byte) []string {
	var tokens []string
	n := len(data)
	for i := 0; i < n; {
		c := data[i]
		if c == '%' {
			for i < n && data[i] != '\n' && data[i] != '\r' {
				i++
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0 {
			i++
			continue
		}
		if c == '(' {
			start := i
			depth := 1
			i++
			for i < n && depth > 0 {
				if data[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if data[i] == '(' {
					depth++
				} else if data[i] == ')' {
					depth--
				}
				i++
			}
			tokens = append(tokens, string(data[start:i]))
			continue
		}
		if c == '<' && i+1 < n && data[i+1] == '<' {
			tokens = append(tokens, "<<")
			i += 2
			continue
		}
		if c == '>' && i+1 < n && data[i+1] == '>' {
			tokens = append(tokens, ">>")
			i += 2
			continue
		}
		if c == '<' {
			start := i
			i++
			for i < n && data[i] != '>' {
				i++
			}
			if i < n {
				i++
			}
			tokens = append(tokens, string(data[start:i]))
			continue
		}
		if c == '[' || c == ']' {
			tokens = append(tokens, string(c))
			i++
			continue
		}
		start := i
		if c == '/' {
			i++
		}
		for i < n {
			b := data[i]
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == 0 ||
				b == '(' || b == ')' || b == '<' || b == '>' || b == '[' || b == ']' || b == '/' || b == '%' {
				break
			}
			i++
		}
		tokens = append(tokens, string(data[start:i]))
	}
	return tokens
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func dominantStep(coords []float64) float64 {
	if len(coords) < 2 {
		return 0
	}
	counts := map[float64]int{}
	for i := 1; i < len(coords); i++ {
		d := round4(coords[i] - coords[i-1])
		if d > 1.0 {
			counts[d]++
		}
	}
	bestStep, bestCount := 0.0, 0
	for d, c := range counts {
		if c > bestCount || (c == bestCount && d > bestStep) {
			bestStep, bestCount = d, c
		}
	}
	return bestStep
}

func parseVectorStream(rs rawStream) VectorStream {
	vs := VectorStream{Object: rs.obj, Source: rs.source, BBox: rs.bbox, Curves: []VectorCurve{}}
	minSpanX, minSpanY := 80.0, 60.0
	if len(rs.bbox) == 4 {
		w := math.Abs(rs.bbox[2] - rs.bbox[0])
		h := math.Abs(rs.bbox[3] - rs.bbox[1])
		if w > 0 {
			minSpanX = math.Max(40.0, w*0.25)
		}
		if h > 0 {
			minSpanY = math.Max(40.0, h*0.25)
		}
	}
	type gstate struct {
		stroke [3]float64
		fill   [3]float64
	}
	state := gstate{}
	var stack []gstate
	var nums []float64
	var path [][2]float64
	var lastRect [4]float64
	hasRect := false
	gridXSet := map[float64]bool{}
	gridYSet := map[float64]bool{}

	flushStroke := func() {
		defer func() { path = nil; hasRect = false }()
		if len(path) >= 4 {
			xmin, xmax := path[0][0], path[0][0]
			ymin, ymax := path[0][1], path[0][1]
			pts := make([][2]float64, len(path))
			for i, p := range path {
				pts[i] = [2]float64{round6(p[0]), round6(p[1])}
				if p[0] < xmin {
					xmin = p[0]
				}
				if p[0] > xmax {
					xmax = p[0]
				}
				if p[1] < ymin {
					ymin = p[1]
				}
				if p[1] > ymax {
					ymax = p[1]
				}
			}
			// Ignore trivial closed boxes (4-point rectangular frames).
			if len(pts) <= 5 && (xmax-xmin == 0 || ymax-ymin == 0) {
				return
			}
			vs.Curves = append(vs.Curves, VectorCurve{
				ID:     fmt.Sprintf("s%d_c%d", rs.obj, len(vs.Curves)+1),
				Stream: rs.obj,
				Source: rs.source,
				Color:  [3]float64{round4(state.stroke[0]), round4(state.stroke[1]), round4(state.stroke[2])},
				Count:  len(pts),
				XMin:   round4(xmin), XMax: round4(xmax), YMin: round4(ymin), YMax: round4(ymax),
				Points: pts,
			})
			return
		}
		if len(path) == 2 {
			dx := math.Abs(path[1][0] - path[0][0])
			dy := math.Abs(path[1][1] - path[0][1])
			if dy < 1e-3 && dx >= minSpanX {
				gridYSet[round4(path[0][1])] = true
			} else if dx < 1e-3 && dy >= minSpanY {
				gridXSet[round4(path[0][0])] = true
			}
		}
	}
	flushFill := func() {
		if hasRect && math.Abs(lastRect[2]) >= 15 && math.Abs(lastRect[3]) >= 8 &&
			state.fill[0] >= 0.96 && state.fill[1] >= 0.96 && state.fill[2] >= 0.96 {
			// Exclude full-figure canvas backgrounds.
			isCanvas := len(rs.bbox) == 4 && math.Abs(lastRect[2]) >= math.Abs(rs.bbox[2]-rs.bbox[0])*0.95 &&
				math.Abs(lastRect[3]) >= math.Abs(rs.bbox[3]-rs.bbox[1])*0.95
			if !isCanvas {
				vs.WhiteBoxes++
			}
		}
		path = nil
		hasRect = false
	}

	for _, tok := range tokenizePDF(rs.data) {
		if v, err := strconv.ParseFloat(tok, 64); err == nil {
			nums = append(nums, v)
			continue
		}
		switch tok {
		case "q":
			stack = append(stack, state)
		case "Q":
			if len(stack) > 0 {
				state = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
		case "RG", "SCN", "SC":
			if len(nums) >= 3 {
				n := len(nums)
				state.stroke = [3]float64{nums[n-3], nums[n-2], nums[n-1]}
			}
		case "G":
			if len(nums) >= 1 {
				g := nums[len(nums)-1]
				state.stroke = [3]float64{g, g, g}
			}
		case "K":
			if len(nums) >= 4 {
				n := len(nums)
				c, m, y, k := nums[n-4], nums[n-3], nums[n-2], nums[n-1]
				state.stroke = [3]float64{(1 - c) * (1 - k), (1 - m) * (1 - k), (1 - y) * (1 - k)}
			}
		case "rg", "scn", "sc":
			if len(nums) >= 3 {
				n := len(nums)
				state.fill = [3]float64{nums[n-3], nums[n-2], nums[n-1]}
			}
		case "g":
			if len(nums) >= 1 {
				g := nums[len(nums)-1]
				state.fill = [3]float64{g, g, g}
			}
		case "m":
			if len(nums) >= 2 {
				n := len(nums)
				if len(path) >= 4 {
					flushStroke()
				}
				path = [][2]float64{{nums[n-2], nums[n-1]}}
				hasRect = false
			}
		case "l":
			if len(nums) >= 2 {
				n := len(nums)
				path = append(path, [2]float64{nums[n-2], nums[n-1]})
			}
		case "re":
			if len(nums) >= 4 {
				n := len(nums)
				lastRect = [4]float64{nums[n-4], nums[n-3], nums[n-2], nums[n-1]}
				hasRect = true
				path = nil
			}
		case "S", "s":
			flushStroke()
		case "f", "f*", "F":
			flushFill()
		case "B", "B*", "b", "b*":
			flushStroke()
			flushFill()
		case "n":
			path = nil
			hasRect = false
		}
		nums = nums[:0]
	}

	for x := range gridXSet {
		vs.GridX = append(vs.GridX, x)
	}
	for y := range gridYSet {
		vs.GridY = append(vs.GridY, y)
	}
	slices.Sort(vs.GridX)
	slices.Sort(vs.GridY)
	vs.StepX = dominantStep(vs.GridX)
	vs.StepY = dominantStep(vs.GridY)
	return vs
}

func pdfPageCount(data []byte) int {
	return len(orderedPageObjects(parsePDFObjects(data)))
}

// ExtractPageVectors parses vector curves and axis gridlines from a 1-based PDF page.
func ExtractPageVectors(pdfPath string, page int) (PageVectors, error) {
	if page < 1 {
		return PageVectors{}, errors.New("page must be >= 1")
	}
	data, err := os.ReadFile(pdfPath)
	if err != nil {
		return PageVectors{}, err
	}
	objs := parsePDFObjects(data)
	pages := orderedPageObjects(objs)
	if page > len(pages) {
		return PageVectors{}, fmt.Errorf("page %d exceeds PDF page count %d", page, len(pages))
	}
	pv := PageVectors{Page: page, Streams: []VectorStream{}}
	for _, rs := range collectPageStreams(objs, pages[page-1]) {
		vs := parseVectorStream(rs)
		if len(vs.Curves) > 0 || len(vs.GridX) > 0 || len(vs.GridY) > 0 || vs.WhiteBoxes > 0 {
			pv.Streams = append(pv.Streams, vs)
		}
	}
	return pv, nil
}

func unescapePDFString(lit string) string {
	if len(lit) < 2 || lit[0] != '(' || lit[len(lit)-1] != ')' {
		return ""
	}
	inner := lit[1 : len(lit)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
			switch inner[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '(', ')', '\\':
				b.WriteByte(inner[i])
			default:
				b.WriteByte(inner[i])
			}
			continue
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

func alphaCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

// PDF uses row vectors. m.then(n) applies m in local space, then n.
type pdfMatrix [6]float64

var pdfIdentity = pdfMatrix{1, 0, 0, 1, 0, 0}

func (m pdfMatrix) then(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func formMatrix(header []byte) pdfMatrix {
	var m pdfMatrix
	match := matrixRe.FindSubmatch(header)
	if match == nil {
		return pdfIdentity
	}
	values := strings.Fields(string(match[1]))
	if len(values) != len(m) {
		return pdfIdentity
	}
	for i, v := range values {
		m[i], _ = strconv.ParseFloat(v, 64)
	}
	return m
}

// ScanHiddenText inspects PDF content streams for text rendered invisibly
// (3 Tr), white-on-white fill, or micro-font (<= 1.5 pt) on pages that also
// contain ordinary visible text.
func ScanHiddenText(data []byte) []HiddenSpan {
	objs := parsePDFObjects(data)
	pages := orderedPageObjects(objs)
	var findings []HiddenSpan
	for pageIdx, pageID := range pages {
		visibleAlpha := 0
		hiddenByReason := map[string][]string{}
		type tstate struct {
			tr                int
			fontSize, fillLum float64
			ctm               pdfMatrix
		}
		type rect struct{ x0, y0, x1, y1 float64 }
		active := map[int]bool{}
		var scan func([]byte, []byte, tstate)
		scan = func(data, dict []byte, st tstate) {
			forms := map[string]int{}
			for _, ref := range namedRefRe.FindAllSubmatch(xObjectDict(objs, dict), -1) {
				forms[string(ref[1])], _ = strconv.Atoi(string(ref[2]))
			}
			var name string
			var stack []tstate
			var darkRects []rect
			hasDarkFill := false
			var lastRect [4]float64
			hasRect := false
			inText := false
			tm := pdfIdentity
			var nums []float64
			var pendingStrings []string
			inArray := false

			onDarkBg := func() bool {
				if !hasDarkFill {
					return false
				}
				// Embedded figure Form XObjects commonly transform coordinates via cm
				// and draw white labels over dark bars or heatmap cells.
				if ptexFileRe.Match(dict) {
					return true
				}
				tx, ty := tm[4], tm[5]
				for _, r := range darkRects {
					if tx >= r.x0-6 && tx <= r.x1+6 && ty >= r.y0-6 && ty <= r.y1+6 {
						return true
					}
				}
				return false
			}

			recordText := func(s string) {
				s = strings.TrimSpace(s)
				if s == "" {
					return
				}
				trm := tm.then(st.ctm)
				size := st.fontSize * math.Hypot(trm[2], trm[3])
				reason := ""
				switch {
				case st.tr == 3:
					reason = "invisible_render_mode"
				case st.fillLum >= 0.98 && !onDarkBg():
					reason = "white_on_white_text"
				case size > 0 && size <= 1.5:
					reason = "micro_font_text"
				}
				if reason == "" {
					visibleAlpha += alphaCount(s)
				} else {
					hiddenByReason[reason] = append(hiddenByReason[reason], s)
				}
			}

			for _, tok := range tokenizePDF(data) {
				if strings.HasPrefix(tok, "/") {
					name = tok
					continue
				}
				if v, err := strconv.ParseFloat(tok, 64); err == nil {
					nums = append(nums, v)
					continue
				}
				if strings.HasPrefix(tok, "(") {
					pendingStrings = append(pendingStrings, unescapePDFString(tok))
					continue
				}
				switch tok {
				case "[":
					inArray = true
					pendingStrings = pendingStrings[:0]
				case "]":
					inArray = false
				case "q":
					stack = append(stack, st)
				case "Q":
					if len(stack) > 0 {
						st = stack[len(stack)-1]
						stack = stack[:len(stack)-1]
					}
				case "cm":
					if len(nums) >= 6 {
						st.ctm = pdfMatrix(nums[len(nums)-6:]).then(st.ctm)
					}
				case "Do":
					id := forms[name]
					body := objs[id]
					if active[id] || len(active) >= 32 || !subtypeFrmRe.Match(body) {
						break
					}
					if header, raw, ok := decodePDFStream(body); ok {
						child := st
						child.ctm = formMatrix(header).then(st.ctm)
						// Guard the current path only: the same form may be
						// painted again with a different transform.
						active[id] = true
						scan(raw, header, child)
						delete(active, id)
					}
				case "BT":
					inText = true
					tm = pdfIdentity
				case "ET":
					inText = false
					pendingStrings = pendingStrings[:0]
				case "Tm":
					if len(nums) >= 6 {
						tm = pdfMatrix(nums[len(nums)-6:])
					}
				case "Td", "TD":
					if len(nums) >= 2 {
						n := len(nums)
						tm = pdfMatrix{1, 0, 0, 1, nums[n-2], nums[n-1]}.then(tm)
					}
				case "re":
					if len(nums) >= 4 {
						n := len(nums)
						lastRect = [4]float64{nums[n-4], nums[n-3], nums[n-2], nums[n-1]}
						hasRect = true
					}
				case "f", "f*", "F", "B", "B*", "b", "b*":
					if st.fillLum < 0.85 {
						hasDarkFill = true
						if hasRect {
							x0, y0 := lastRect[0], lastRect[1]
							x1, y1 := x0+lastRect[2], y0+lastRect[3]
							if x0 > x1 {
								x0, x1 = x1, x0
							}
							if y0 > y1 {
								y0, y1 = y1, y0
							}
							darkRects = append(darkRects, rect{x0, y0, x1, y1})
						}
					}
					hasRect = false
				case "n", "S", "s":
					hasRect = false
				case "Tr":
					if len(nums) >= 1 {
						st.tr = int(nums[len(nums)-1])
					}
				case "Tf":
					if len(nums) >= 1 {
						st.fontSize = math.Abs(nums[len(nums)-1])
					}
				case "rg", "scn", "sc":
					if len(nums) >= 3 {
						n := len(nums)
						st.fillLum = 0.2126*nums[n-3] + 0.7152*nums[n-2] + 0.0722*nums[n-1]
					}
				case "g":
					if len(nums) >= 1 {
						st.fillLum = nums[len(nums)-1]
					}
				case "k":
					if len(nums) >= 4 {
						n := len(nums)
						c, m, y, k := nums[n-4], nums[n-3], nums[n-2], nums[n-1]
						r := (1 - c) * (1 - k)
						g := (1 - m) * (1 - k)
						b := (1 - y) * (1 - k)
						st.fillLum = 0.2126*r + 0.7152*g + 0.0722*b
					}
				case "Tj", "'", "\"":
					if inText && len(pendingStrings) > 0 {
						recordText(pendingStrings[len(pendingStrings)-1])
					}
					pendingStrings = pendingStrings[:0]
				case "TJ":
					if inText && !inArray && len(pendingStrings) > 0 {
						recordText(strings.Join(pendingStrings, ""))
					}
					pendingStrings = pendingStrings[:0]
				}
				if !inArray {
					nums = nums[:0]
				}
			}
		}
		// A page's Contents array is one logical stream, including q/Q state.
		page := objs[pageID]
		var parts [][]byte
		for _, id := range pageContents(page) {
			if _, raw, ok := decodePDFStream(objs[id]); ok {
				parts = append(parts, raw)
			}
		}
		scan(bytes.Join(parts, []byte("\n")), page, tstate{fontSize: 10, ctm: pdfIdentity})
		// Require ordinary visible text on the same page so scanned PDF/A
		// invisible OCR layers are never misclassified as hidden injections.
		if visibleAlpha < 40 {
			continue
		}
		for _, reason := range []string{"invisible_render_mode", "white_on_white_text", "micro_font_text"} {
			joined := strings.Join(hiddenByReason[reason], " ")
			if alphaCount(joined) >= 20 {
				if len(joined) > 500 {
					joined = joined[:500]
				}
				findings = append(findings, HiddenSpan{Page: pageIdx + 1, Reason: reason, Text: joined})
			}
		}
	}
	return findings
}

func alphaTokens(s string) []string {
	var out []string
	var cur strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// stripHiddenText blanks manuscript lines that belong to detected hidden PDF
// text spans, preserving line numbering and section/figure offsets.
func (p *Bundle) stripHiddenText() {
	if len(p.HiddenText) == 0 {
		return
	}
	hiddenNorm := make([]string, 0, len(p.HiddenText))
	for _, h := range p.HiddenText {
		toks := alphaTokens(h.Text)
		if len(toks) > 0 {
			hiddenNorm = append(hiddenNorm, " "+strings.Join(toks, " ")+" ")
		}
	}
	if len(hiddenNorm) == 0 {
		return
	}
	for i, line := range p.Lines {
		toks := alphaTokens(line)
		if len(toks) < 4 {
			continue
		}
		needle := " " + strings.Join(toks, " ") + " "
		cleared := false
		for _, hay := range hiddenNorm {
			if strings.Contains(hay, needle) {
				p.Lines[i] = ""
				cleared = true
				break
			}
		}
		if cleared {
			continue
		}
		for _, h := range p.HiddenText {
			span := strings.TrimSpace(h.Text)
			if len(span) >= 20 {
				idx := strings.Index(strings.ToLower(p.Lines[i]), strings.ToLower(span))
				if idx >= 0 {
					p.Lines[i] = strings.TrimSpace(p.Lines[i][:idx] + " " + p.Lines[i][idx+len(span):])
				}
			}
		}
	}
}
