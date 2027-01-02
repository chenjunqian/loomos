// Package renderer translates uidesc.DescNode trees into MyGo native UI.
//
// Rendering is host-side: interpreted plugins are called only when the
// structure cache is stale (page/slot registration or navigation changes).
// Signal bindings, Show/For evaluation and TextInput edits are handled every
// frame directly on the host without calling Yaegi, which keeps typing focus
// and avoids rebuilding the page through the interpreter on every keystroke.
package renderer

import (
	"context"
	"fmt"
	"hash"
	"hash/fnv"
	"log"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"

	gom "github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"loomos/internal/host"
	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

// Renderer renders the host's current page into a MyGo view.
type Renderer struct {
	host       *host.Host
	staticTree *uidesc.DescNode
	// pageID, when set, renders one registered page directly instead of the
	// host's current page and shell wrapper. Plugin windows use this so a
	// settings or tool window is independent from main navigation.
	pageID string

	cachedVersion uint64
	cachedTree    uidesc.DescNode
	hasCache      bool

	inputs       map[string]*string
	navMenus     map[string]*navMenuState
	scrolls      map[string]*scrollFollowState
	splits       map[string]*float32
	splitLayouts map[string]splitLayout
	windowWidth  float32
	codeViews    map[string]*codeViewState
}

// splitLayout remembers the previous geometry and input of one Split so
// window-relative percentage widths can convert against its room width
// without re-running page providers.
type splitLayout struct {
	room    float32
	rawSize float32
	percent bool
	known   bool
}

type codeViewState struct {
	st            *editor.State
	buf           *editor.Buffer
	text          string
	hasText       bool
	path          string
	language      string
	diffBase      *editor.Buffer
	diffBaseText  string
	syncedVersion uint64
}

type scrollFollowState struct {
	view          ui.ScrollState
	signature     uint64
	hasSignature  bool
	key           string
	hasKey        bool
	following     bool
	pendingVerify bool
	lastY         float32
	hasLastY      bool
}

type navMenuState struct {
	open          bool
	seenThisFrame bool
	query         string
	activeIndex   int
	items         []any
	itemBCs       []bindContext
	selectRef     uidesc.CommandRef
	clearOnSelect bool
	scrollDirty   bool
}

// New creates a renderer backed by the host registry.
func New(h *host.Host) *Renderer {
	return &Renderer{
		host:         h,
		inputs:       map[string]*string{},
		navMenus:     map[string]*navMenuState{},
		scrolls:      map[string]*scrollFollowState{},
		splits:       map[string]*float32{},
		splitLayouts: map[string]splitLayout{},
		codeViews:    map[string]*codeViewState{},
	}
}

// NewPage creates a renderer bound to one registered page ID. The page is
// rendered directly without the shell frame, which is how plugin windows show
// their own settings or tool pages.
func NewPage(h *host.Host, pageID string) *Renderer {
	return &Renderer{
		host:         h,
		pageID:       pageID,
		inputs:       map[string]*string{},
		navMenus:     map[string]*navMenuState{},
		scrolls:      map[string]*scrollFollowState{},
		splits:       map[string]*float32{},
		splitLayouts: map[string]splitLayout{},
		codeViews:    map[string]*codeViewState{},
	}
}

// NewStatic creates a renderer that always renders one hardcoded tree. It is
// useful for the M0 bootstrap window and for isolated renderer tests.
func NewStatic(tree uidesc.DescNode) *Renderer {
	if err := uidesc.Validate(tree); err != nil {
		tree = uidesc.ErrorNode(err.Error())
	}
	return &Renderer{
		staticTree:   &tree,
		inputs:       map[string]*string{},
		navMenus:     map[string]*navMenuState{},
		scrolls:      map[string]*scrollFollowState{},
		splits:       map[string]*float32{},
		splitLayouts: map[string]splitLayout{},
		codeViews:    map[string]*codeViewState{},
	}
}

func (r *Renderer) scrollState(key string) *scrollFollowState {
	if r.scrolls == nil {
		r.scrolls = map[string]*scrollFollowState{}
	}
	st, ok := r.scrolls[key]
	if !ok {
		st = &scrollFollowState{}
		r.scrolls[key] = st
	}
	return st
}

func (r *Renderer) navMenu(group string) *navMenuState {
	if r.navMenus == nil {
		r.navMenus = map[string]*navMenuState{}
	}
	nav, ok := r.navMenus[group]
	if !ok {
		nav = &navMenuState{}
		r.navMenus[group] = nav
	}
	return nav
}

func (r *Renderer) splitSize(key string) *float32 {
	if r.splits == nil {
		r.splits = map[string]*float32{}
	}
	size, ok := r.splits[key]
	if !ok {
		v := float32(0)
		size = &v
		r.splits[key] = size
	}
	return size
}

func (r *Renderer) splitLayout(key string) splitLayout {
	if r.splitLayouts == nil {
		return splitLayout{}
	}
	return r.splitLayouts[key]
}

func (r *Renderer) setSplitLayout(key string, layout splitLayout) {
	if r.splitLayouts == nil {
		r.splitLayouts = map[string]splitLayout{}
	}
	r.splitLayouts[key] = layout
}

// effectivePercentShare floors the reset/default percent share at the DIP
// width in the percentFloor prop so small windows keep usable side panels.
// The floor never takes more than a quarter of the window width, and the
// user may still drag a pane below it down to the SplitLimits minimum.
func (r *Renderer) effectivePercentShare(props map[string]any, share float32) float32 {
	if floor, ok := propNumber(props, "percentFloor"); ok && floor > 0 && r.windowWidth > 0 {
		if reset, ok := propNumber(props, "reset"); ok && math.Abs(float64(share-reset)) <= 0.01 {
			floorShare := floor * 100 / r.windowWidth
			if floorShare > 25 {
				floorShare = 25
			}
			if floorShare > share {
				share = floorShare
			}
		}
	}
	if share > 100 {
		share = 100
	}
	return share
}

func (r *Renderer) codeView(key string) *codeViewState {
	if r.codeViews == nil {
		r.codeViews = map[string]*codeViewState{}
	}
	cv, ok := r.codeViews[key]
	if !ok {
		cv = &codeViewState{}
		r.codeViews[key] = cv
	}
	return cv
}

func newCodeViewTheme() *editor.Theme {
	theme := editor.DefaultTheme(ui.DarkTheme())
	theme.Background = ui.Hex("#171717")
	theme.Text = ui.Hex("#d4d4d4")
	theme.Added = ui.Hex("#5ecc71")
	theme.Modified = ui.Hex("#e2c08d")
	theme.Deleted = ui.Hex("#ff6762")
	return theme
}

// Content returns the MyGo window content for this renderer.
func (r *Renderer) Content() gom.Content {
	return ui.View(r.View)
}

// View is the MyGo view function. MyGo calls it on the main thread.
//
// Validation happens only when buildTree() rebuilds the cached description
// tree, never on frames served from the structural cache.
func (r *Renderer) View(c *ui.Context) {
	for _, nav := range r.navMenus {
		nav.seenThisFrame = false
	}
	tree := r.resolveTree()
	// The keyed wrapper fills the window so percent-width Splits can size
	// against the whole app window width without re-running page providers.
	frame := ui.Column(c.Key("loomos-view-frame")).Fill()
	if w := frame.LayoutBounds().W; w > 0 && w != r.windowWidth {
		r.windowWidth = w
		if c != nil {
			// One follow-up frame lets nested percent Splits convert against
			// their new room width after the window resized.
			c.AnimationFrame()
		}
	}
	frame.Children(func() {
		r.renderNode(c, tree, bindContext{anchors: map[string]ui.Element{}}, "root")
	})
	for _, nav := range r.navMenus {
		if !nav.seenThisFrame {
			nav.open = false
			nav.items = nil
			nav.itemBCs = nil
			nav.activeIndex = 0
			nav.query = ""
			nav.scrollDirty = false
		}
	}
}

func (r *Renderer) resolveTree() uidesc.DescNode {
	if r.host == nil {
		if r.staticTree != nil {
			return *r.staticTree
		}
		return uidesc.ErrorNode("no UI host")
	}
	for attempt := 0; attempt < 2; attempt++ {
		version := r.host.StructureVersion()
		if r.hasCache && version == r.cachedVersion {
			return r.cachedTree
		}
		tree := r.buildTree()
		if r.host.StructureVersion() == version {
			r.cachedTree = tree
			r.cachedVersion = version
			r.hasCache = true
			return tree
		}
	}
	tree := r.buildTree()
	r.cachedTree = tree
	r.cachedVersion = r.host.StructureVersion()
	r.hasCache = true
	return tree
}

func (r *Renderer) buildTree() uidesc.DescNode {
	h := r.host
	if r.pageID != "" {
		node, err := h.PageNode(r.pageID)
		if err != nil {
			return uidesc.ErrorNode(err.Error())
		}
		tree := r.resolveSlots(node, nil)
		if err := uidesc.Validate(tree); err != nil {
			return uidesc.ErrorNode(err.Error())
		}
		return tree
	}
	current := h.CurrentPage()
	if current == "" {
		return uidesc.ErrorNode("no pages registered")
	}

	var tree uidesc.DescNode
	if current != "shell" && h.HasPage("shell") {
		shellNode, err := h.PageNode("shell")
		if err != nil {
			return uidesc.ErrorNode(err.Error())
		}
		activeNode, err := h.PageNode(current)
		if err != nil {
			return uidesc.ErrorNode(err.Error())
		}
		activeNode = r.resolveSlots(activeNode, nil)
		tree = r.resolveSlots(shellNode, &activeNode)
	} else {
		node, err := h.PageNode(current)
		if err != nil {
			return uidesc.ErrorNode(err.Error())
		}
		tree = r.resolveSlots(node, nil)
	}
	if err := uidesc.Validate(tree); err != nil {
		return uidesc.ErrorNode(err.Error())
	}
	return tree
}

// resolveSlots expands Slot nodes and merges contributions. content, when
// non-nil, replaces the default content of the shell's "content" slot.
func (r *Renderer) resolveSlots(node uidesc.DescNode, content *uidesc.DescNode) uidesc.DescNode {
	if node.Type == uidesc.TypeSlot {
		return r.resolveSlotNode(node, content)
	}
	if len(node.Children) > 0 {
		children := make([]uidesc.DescNode, len(node.Children))
		for i, child := range node.Children {
			children[i] = r.resolveSlots(child, content)
		}
		node.Children = children
	}
	return node
}

func (r *Renderer) resolveSlotNode(node uidesc.DescNode, content *uidesc.DescNode) uidesc.DescNode {
	name := propString(node.Props, "name")
	base := make([]uidesc.DescNode, len(node.Children))
	copy(base, node.Children)
	for i := range base {
		base[i] = r.resolveSlots(base[i], nil)
	}
	if name == "content" && content != nil {
		base = []uidesc.DescNode{*content}
	}
	if r.host == nil {
		return nodeWithChildren(node, base)
	}
	contributions := r.host.SlotContributions(name)
	if len(contributions) == 0 {
		return nodeWithChildren(node, base)
	}

	sort.SliceStable(contributions, func(i, j int) bool {
		if contributions[i].Priority != contributions[j].Priority {
			return contributions[i].Priority < contributions[j].Priority
		}
		return contributions[i].Seq < contributions[j].Seq
	})

	var replaces, appends, wraps []host.SlotContribution
	for _, c := range contributions {
		switch c.Mode {
		case pluginapi.SlotReplace:
			replaces = append(replaces, c)
		case pluginapi.SlotAppend:
			appends = append(appends, c)
		case pluginapi.SlotWrap:
			wraps = append(wraps, c)
		}
	}

	// 1. Highest-priority replace (the last entry at the highest priority).
	if len(replaces) > 0 {
		choice := replaces[len(replaces)-1]
		nodes, err := choice.Provider(pluginapi.SlotContext{SlotName: name, Children: base})
		if err != nil {
			base = []uidesc.DescNode{uidesc.ErrorNode("slot " + name + ": " + err.Error())}
		} else {
			base = resolveAll(r, nodes)
		}
	}

	// 2. Append in ascending priority order.
	for _, c := range appends {
		nodes, err := c.Provider(pluginapi.SlotContext{SlotName: name, Children: base})
		if err != nil {
			base = append(base, uidesc.ErrorNode("slot "+name+": "+err.Error()))
			continue
		}
		base = append(base, resolveAll(r, nodes)...)
	}

	// 3. Wrap in ascending priority order.
	for _, c := range wraps {
		nodes, err := c.Provider(pluginapi.SlotContext{SlotName: name, Children: base})
		if err != nil {
			base = []uidesc.DescNode{uidesc.ErrorNode("slot " + name + ": " + err.Error())}
			continue
		}
		base = resolveAll(r, nodes)
	}

	return nodeWithChildren(node, base)
}

func resolveAll(r *Renderer, nodes []uidesc.DescNode) []uidesc.DescNode {
	out := make([]uidesc.DescNode, len(nodes))
	for i, n := range nodes {
		out[i] = r.resolveSlots(n, nil)
	}
	return out
}

func nodeWithChildren(node uidesc.DescNode, children []uidesc.DescNode) uidesc.DescNode {
	// Turn the Slot node into a transparent Column holding merged children.
	return uidesc.DescNode{
		Type:     uidesc.TypeColumn,
		ID:       node.ID,
		Props:    node.Props,
		Bind:     map[string]string{},
		On:       map[string]uidesc.CommandRef{},
		Children: children,
	}
}

type bindContext struct {
	item     any
	hasItem  bool
	index    int
	hovered  bool
	hasHover bool
	anchors  map[string]ui.Element
	navMenu  *navMenuState
	active   bool
}

func (bc bindContext) withHover(hovered bool) bindContext {
	bc.hovered = hovered
	bc.hasHover = true
	return bc
}

func (r *Renderer) renderChildren(c *ui.Context, nodes []uidesc.DescNode, bc bindContext, path string) {
	for i := range nodes {
		r.renderNode(c, nodes[i], bc, fmt.Sprintf("%s.%d", path, i))
	}
}

func (r *Renderer) renderNode(c *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	key := nodeKey(node, path)
	cc := c
	if key != "" {
		cc = c.Key(key)
	}
	switch node.Type {
	case uidesc.TypeColumn:
		if overlay, _ := node.Props["overlay"].(bool); overlay {
			r.renderOverlayColumn(c, node, bc, path)
			return
		}
		el := r.applyStyle(ui.Column(cc), node, bc)
		if anchorKey := propString(node.Props, "anchorKey"); anchorKey != "" && bc.anchors != nil {
			bc.anchors[anchorKey] = el
		}
		el.Children(func() {
			r.renderChildren(c, node.Children, bc, path)
		})
	case uidesc.TypeRow:
		el := r.applyStyle(ui.Row(cc), node, bc)
		if anchorKey := propString(node.Props, "anchorKey"); anchorKey != "" && bc.anchors != nil {
			bc.anchors[anchorKey] = el
		}
		el.Children(func() {
			r.renderChildren(c, node.Children, bc, path)
		})
	case uidesc.TypeBox:
		el := r.applyStyle(ui.Box(cc), node, bc)
		if anchorKey := propString(node.Props, "anchorKey"); anchorKey != "" && bc.anchors != nil {
			bc.anchors[anchorKey] = el
		}
		el.Children(func() {
			r.renderChildren(c, node.Children, bc, path)
		})
	case uidesc.TypeScroll:
		el := r.applyStyle(ui.Scroll(cc), node, bc)
		// followEnd pins the scroll container to its latest content until the
		// user scrolls away, and follows again once they scroll back down.
		// followEndKey optionally identifies the viewed content (for example
		// the active session); changing it resets following to the end.
		if followEnd, _ := node.Props["followEnd"].(bool); followEnd {
			st := r.scrollState(key)
			followKey := r.scrollFollowKey(node, bc)
			observedY := st.view.Y
			atBottom := observedY >= st.view.MaxY-0.5
			// Growth of the content or a parent layout change leaves the
			// offset where it was, while the user scrolling up lowers it.
			// Comparing the offset tells the two apart.
			offsetDidNotDecrease := !st.hasLastY || observedY >= st.lastY-0.5
			verifying := st.pendingVerify
			st.pendingVerify = false
			forced := false
			switch {
			case !st.hasKey || followKey != st.key:
				// First render or a new view identity (for example another
				// session): start at the latest content regardless of where
				// the previous identity was scrolled.
				st.key, st.hasKey = followKey, true
				st.following = true
				st.signature, st.hasSignature = r.followScrollSignature(c, node, bc, path), true
				st.view.Y = math.MaxFloat32
				forced = true
			case st.following && atBottom:
				// At the end: follow content changes by forcing the offset
				// past the content so layout clamps it to the real end.
				// Leaving the offset alone while nothing changed avoids
				// requesting a frame every time.
				sig := r.followScrollSignature(c, node, bc, path)
				if st.hasSignature && sig != st.signature {
					st.view.Y = math.MaxFloat32
					forced = true
				}
				st.signature, st.hasSignature = sig, true
			case st.following && offsetDidNotDecrease:
				// The end moved away without the user scrolling up (the
				// viewport shrank, as when the composer grew): stay pinned.
				st.signature, st.hasSignature = r.followScrollSignature(c, node, bc, path), true
				st.view.Y = math.MaxFloat32
				forced = true
			case st.following:
				// The user scrolled up: leave the offset and wait until
				// they scroll back to the end to follow again.
				st.following = false
				st.hasSignature = false
			case atBottom:
				// The user scrolled back down to the latest content.
				st.following = true
				st.signature, st.hasSignature = r.followScrollSignature(c, node, bc, path), true
			default:
				st.hasSignature = false
			}
			// A forced offset makes MyGo request the next frame itself.
			// Otherwise verify the layout once, so a parent layout change
			// outside this subtree is noticed after layout.
			if !verifying && !forced && st.following && c != nil {
				c.AnimationFrame()
				st.pendingVerify = true
			}
			st.lastY, st.hasLastY = observedY, true
			el = el.TrackScroll(&st.view)
		}
		el.Children(func() {
			r.renderChildren(c, node.Children, bc, path)
		})
	case uidesc.TypeSplit:
		r.renderSplit(c, cc, node, bc, path)
	case uidesc.TypeCodeView:
		r.renderCodeView(c, cc, node, bc, path)
	case uidesc.TypeSpacer:
		r.applyStyle(ui.Spacer(cc), node, bc)
	case uidesc.TypeDivider:
		r.applyStyle(ui.Divider(cc), node, bc)
	case uidesc.TypeText:
		r.renderText(c, cc, node, bc, path)
	case uidesc.TypeButton:
		r.renderButton(c, cc, node, bc, path)
	case uidesc.TypeIcon:
		r.renderIcon(cc, node, bc)
	case uidesc.TypeTextInput:
		r.renderTextInput(cc, node, bc, path)
	case uidesc.TypeTextArea:
		r.renderTextArea(cc, node, bc, path)
	case uidesc.TypeShow:
		if r.truthyBinding(node, "when", "when", bc) {
			r.renderChildren(c, node.Children, bc, path)
		}
	case uidesc.TypeFor:
		items := r.itemsValue(node, bc)
		nav := bc.navMenu
		if nav != nil {
			if len(items) == 0 {
				nav.activeIndex = 0
			} else {
				if nav.activeIndex < 0 {
					nav.activeIndex = 0
				} else if nav.activeIndex >= len(items) {
					nav.activeIndex = len(items) - 1
				}
			}
			nav.items = append(nav.items[:0], items...)
			nav.itemBCs = make([]bindContext, len(items))
		}
		for i, item := range items {
			childBC := bindContext{item: item, hasItem: true, index: i, anchors: map[string]ui.Element{}}
			if nav != nil {
				childBC.navMenu = nav
				childBC.active = i == nav.activeIndex
				nav.itemBCs[i] = bindContext{item: item, hasItem: true, index: i}
			}
			childPath := fmt.Sprintf("%s[%d]", path, i)
			r.renderChildren(c, node.Children, childBC, childPath)
		}
	case uidesc.TypeSlot:
		// Static/unresolved slot fallback.
		r.renderChildren(c, node.Children, bc, path)
	default:
		// Validated trees never reach this branch.
		r.applyStyle(ui.Text(cc, "Unsupported node: "+node.Type), node, bc)
	}
}

func (r *Renderer) renderButton(c *ui.Context, cc *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	label := r.textValue(node, bc)
	plain, _ := node.Props["plain"].(bool)
	hoverable, _ := node.Props["hoverable"].(bool)
	var el ui.Element
	if plain {
		el = ui.ButtonBase(cc)
	} else {
		el = ui.Button(cc, label)
	}
	el = r.applyStyle(el, node, bc)
	props := r.resolvedProps(node, bc)
	hoverBg := propString(props, "hoverBg")
	hovered := false
	if plain || hoverable || hoverBg != "" {
		hovered = el.Hovered()
	}
	if plain && bc.active && propString(props, "activeBg") != "" {
		if color, ok := safeHex(propString(props, "activeBg")); ok {
			el = el.Background(color)
		}
	} else if hovered && hoverBg != "" {
		if color, ok := safeHex(hoverBg); ok {
			el = el.Background(color)
		}
	}
	if bc.active && bc.navMenu != nil && bc.navMenu.scrollDirty {
		el.ScrollIntoView()
		bc.navMenu.scrollDirty = false
	}
	childBC := bc
	if hoverable {
		childBC = bc.withHover(hovered)
	}
	if len(node.Children) > 0 {
		el.Children(func() {
			r.renderChildren(c, node.Children, childBC, path)
		})
	} else if plain && label != "" {
		el.Children(func() {
			txt := ui.Text(c.Key(nodeKey(node, path)+":label"), label)
			if v, ok := propNumber(props, "fontSize"); ok {
				txt = txt.FontSize(v)
			}
			if v, ok := props["bold"].(bool); ok && v {
				txt = txt.Bold()
			}
			if s, ok := props["color"].(string); ok {
				if color, ok := safeHex(s); ok {
					txt = txt.TextColor(color)
				}
			}
			if v, ok := props["singleLine"].(bool); ok && v {
				txt = txt.SingleLine().MinWidth(0).Shrink(1)
			}
			if s, ok := props["ellipsis"].(string); ok && s != "" {
				txt = txt.Ellipsis(s)
			}
			if v, ok := props["noWrap"].(bool); ok && v {
				txt = txt.NoWrap()
			}
		})
	}
	if anchorKey := propString(node.Props, "anchorKey"); anchorKey != "" && bc.anchors != nil {
		bc.anchors[anchorKey] = el
	}
	if el.Clicked() {
		r.runCommand(c, node.On["click"], bc)
	}
}

func (r *Renderer) renderCodeView(c *ui.Context, cc *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	props := r.resolvedProps(node, bc)
	text := r.textValue(node, bc)
	stateKey := nodeKey(node, path)
	if custom := propString(props, "key"); custom != "" {
		stateKey += ":" + custom
	}
	cv := r.codeView(stateKey)
	if cv.buf == nil {
		cv.buf = editor.NewBuffer("")
		cv.st = &editor.State{
			Buffer:   cv.buf,
			ReadOnly: true,
			Theme:    newCodeViewTheme(),
		}
		cv.syncedVersion = cv.buf.Version()
	}
	textChanged := !cv.hasText || text != cv.text
	if textChanged {
		cv.buf.Reset(text)
		cv.text = text
		cv.hasText = true
		cv.syncedVersion = cv.buf.Version()
	}
	filePath := propString(props, "path")
	language := propString(props, "language")
	pathChanged := filePath != cv.path
	langChanged := language != cv.language
	if textChanged || pathChanged || langChanged {
		cv.path = filePath
		cv.language = language
		var lang *editor.Language
		if language != "" {
			lang = editor.LanguageNamed(language)
		}
		if lang == nil {
			lang = editor.LanguageForText(filePath, text)
		}
		cv.buf.SetLanguage(lang)
		if pathChanged {
			cv.st.SetScrollY(0)
		}
	}

	readOnly := true
	if v, ok := props["readOnly"].(bool); ok {
		readOnly = v
	}
	cv.st.ReadOnly = readOnly
	wrap := false
	if v, ok := props["wrap"].(bool); ok {
		wrap = v
	}
	if v, ok := props["softWrap"].(bool); ok {
		wrap = v
	}
	cv.st.SoftWrap = wrap
	lineNumbers := true
	if v, ok := props["lineNumbers"].(bool); ok {
		lineNumbers = v
	}
	if lineNumbers {
		cv.st.LineNumbers = editor.LineNumbersOn
	} else {
		cv.st.LineNumbers = editor.LineNumbersOff
	}
	if v, ok := propNumber(props, "tabSize"); ok && v > 0 {
		cv.st.TabSize = int(v)
	}
	if v, ok := props["folding"].(bool); ok {
		cv.st.NoFolding = !v
	}
	label := propString(props, "label")
	if label == "" {
		label = "Code viewer"
	}
	cv.st.Label = label

	diffEnabled := false
	if _, ok := node.Props["diffBase"]; ok {
		diffEnabled = true
	}
	if _, ok := node.Bind["diffBase"]; ok {
		diffEnabled = true
	}
	if v, ok := props["diffEnabled"].(bool); ok {
		diffEnabled = v
	}
	if diffEnabled {
		diffBaseText := propString(props, "diffBase")
		if cv.diffBase == nil {
			cv.diffBase = editor.NewBuffer(diffBaseText)
			cv.diffBaseText = diffBaseText
		} else if diffBaseText != cv.diffBaseText {
			cv.diffBase.Reset(diffBaseText)
			cv.diffBaseText = diffBaseText
		}
		cv.st.DiffBase = cv.diffBase
	} else {
		cv.st.DiffBase = nil
	}

	el := editor.View(cc, cv.st)
	if autoFocus, _ := props["autoFocus"].(bool); autoFocus {
		el = el.AutoFocus()
	}
	el = r.applyStyle(el, node, bc)

	if !readOnly {
		if version := cv.buf.Version(); version != cv.syncedVersion {
			newText := cv.buf.String()
			cv.syncedVersion = version
			cv.text = newText
			if expr, ok := node.Bind["text"]; ok && r.host != nil {
				trimmed := strings.TrimSpace(expr)
				if strings.HasPrefix(trimmed, "signal:") {
					_ = r.host.SetSignalValue(strings.TrimPrefix(trimmed, "signal:"), newText)
				}
			}
		}
	}
}

func (r *Renderer) renderSplit(c *ui.Context, cc *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	showSecond := true
	if expr, ok := node.Bind["when"]; ok {
		if v, found := r.resolveBinding(expr, bc); found {
			showSecond = truthy(v)
		} else {
			showSecond = false
		}
	} else if v, ok := node.Props["when"]; ok {
		showSecond = truthy(v)
	}
	renderPane := func(index int) {
		if index < 0 || index >= len(node.Children) {
			return
		}
		r.renderNode(c, node.Children[index], bc, fmt.Sprintf("%s.split%d", path, index))
	}
	key := nodeKey(node, path)
	if !showSecond {
		r.setSplitLayout(key, splitLayout{})
		el := r.applyStyle(ui.Column(cc), node, bc)
		el.Children(func() {
			renderPane(0)
		})
		return
	}
	size := r.splitSize(key)
	props := r.resolvedProps(node, bc)
	percent := truthy(props["percent"])
	signalName := ""
	rawSize := float32(0)
	if expr, ok := node.Bind["size"]; ok {
		trimmed := strings.TrimSpace(expr)
		if strings.HasPrefix(trimmed, "signal:") {
			signalName = strings.TrimPrefix(trimmed, "signal:")
		}
		if v, found := r.resolveBinding(trimmed, bc); found {
			if f, ok := toFloat32(v); ok {
				rawSize = f
			}
		}
	} else if v, ok := propNumber(node.Props, "size"); ok {
		rawSize = v
	}
	if percent {
		fallback := float32(25)
		if v, ok := propNumber(props, "reset"); ok && v > 0 {
			fallback = v
		}
		if rawSize <= 0 {
			rawSize = fallback
		}
		if rawSize > 100 {
			rawSize = 100
		}
	} else if rawSize <= 0 {
		rawSize = 240
	}
	layout := r.splitLayout(key)
	if layout.known && (layout.percent != percent || math.Abs(float64(layout.rawSize-rawSize)) > 0.01) && c != nil {
		// A sibling Split changed size (for example a sidebar share or a
		// collapse); ask for a follow-up frame so nested window-relative
		// Splits reconvert against the new room width.
		c.AnimationFrame()
	}
	if percent {
		// Percent widths are a share of the whole window. MyGo's percent
		// split sizes panes against its own room, so convert with the room
		// width measured on the previous frame.
		effective := r.effectivePercentShare(props, rawSize)
		roomShare := effective
		if r.windowWidth > 0 && layout.room > 0 {
			roomShare = effective * r.windowWidth / layout.room
		}
		if roomShare > 100 {
			roomShare = 100
		}
		*size = roomShare
	} else {
		*size = rawSize
	}
	layout.rawSize = rawSize
	layout.percent = percent
	layout.known = true
	r.setSplitLayout(key, layout)
	first := func() {
		renderPane(0)
	}
	secondPane := func() {
		renderPane(1)
	}
	var el ui.Element
	if percent {
		el = ui.SplitPercent(cc, size, first, secondPane)
	} else {
		el = ui.Split(cc, size, first, secondPane)
	}
	if percent {
		if room := el.LayoutBounds().W; room > 0 {
			if layout.room > 0 && math.Abs(float64(room-layout.room)) > 0.5 && c != nil {
				// The room changed with this layout; one follow-up frame
				// reconverts the window share against the new room width.
				c.AnimationFrame()
			}
			layout.room = room
			r.setSplitLayout(key, layout)
		} else if layout.room == 0 && c != nil {
			// The first layout has not measured this split yet; ask for one
			// follow-up frame so the window-relative share applies.
			c.AnimationFrame()
		}
	}
	if second, _ := props["second"].(bool); second {
		el = el.SplitSecond()
	}
	var limits ui.SplitLimits
	hasLimits := false
	if v, ok := propNumber(props, "firstMin"); ok {
		limits.FirstMin = v
		hasLimits = true
	}
	if v, ok := propNumber(props, "firstMax"); ok {
		limits.FirstMax = v
		hasLimits = true
	}
	if v, ok := propNumber(props, "secondMin"); ok {
		limits.SecondMin = v
		hasLimits = true
	}
	if v, ok := propNumber(props, "secondMax"); ok {
		limits.SecondMax = v
		hasLimits = true
	}
	if hasLimits || percent {
		el = el.SplitLimits(limits)
	}
	if v, ok := propNumber(props, "reset"); ok {
		if percent {
			v = r.effectivePercentShare(props, v)
			if r.windowWidth > 0 && layout.room > 0 {
				v = v * r.windowWidth / layout.room
				if v > 100 {
					v = 100
				}
			}
		}
		el = el.SplitReset(v)
	}
	if v, ok := propNumber(props, "splitGap"); ok {
		el = el.SplitGap(v)
	}
	el = r.applyStyle(el, node, bc)
	if el.Changed() {
		outSize := *size
		if percent {
			outSize = *size
			if r.windowWidth > 0 && layout.room > 0 {
				outSize = *size * layout.room / r.windowWidth
			}
			if outSize > 100 {
				outSize = 100
			}
		}
		if signalName != "" && r.host != nil {
			_ = r.host.SetSignalValue(signalName, float64(outSize))
		}
		if ref, ok := node.On["change"]; ok {
			r.runCommand(c, ref, bc)
		}
	}
}

func (r *Renderer) renderOverlayColumn(c *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	anchorKey := propString(node.Props, "anchorKey")
	var anchor ui.Element
	if bc.anchors != nil {
		anchor = bc.anchors[anchorKey]
	}
	childBC := bc
	if navGroup := propString(node.Props, "navGroup"); navGroup != "" {
		nav := r.navMenu(navGroup)
		wasOpen := nav.open
		nav.seenThisFrame = true
		nav.open = true
		nav.selectRef = node.On["select"]
		nav.clearOnSelect, _ = node.Props["clearInputOnSelect"].(bool)
		nav.items = nav.items[:0]
		nav.itemBCs = nav.itemBCs[:0]
		query := ""
		if qExpr, ok := node.Bind["navQuery"]; ok {
			if qv, qok := r.resolveBinding(qExpr, bc); qok {
				query = stringify(qv)
			}
		}
		if !wasOpen || nav.query != query {
			nav.query = query
			nav.activeIndex = 0
			nav.scrollDirty = true
		}
		childBC.navMenu = nav
	}
	ui.Overlay(c, func() {
		cc := c
		if key := nodeKey(node, path); key != "" {
			cc = c.Key(key)
		}
		el := r.applyStyle(ui.Column(cc), node, bc)
		if anchor.Valid() {
			if matchW, _ := node.Props["matchAnchorWidth"].(bool); matchW {
				if w := anchor.LayoutBounds().W; w > 0 {
					el = el.Width(w)
				}
			}
			at := parseAnchor(propString(node.Props, "attachAt"), ui.AnchorBottomEnd)
			self := parseAnchor(propString(node.Props, "attachSelf"), ui.AnchorTopEnd)
			el = el.AttachTo(anchor, at, self)
		}
		el.Children(func() {
			r.renderChildren(c, node.Children, childBC, path)
		})
		if ref, ok := node.On["dismiss"]; ok {
			if el.PressedOutside() || el.OverlayShortcut(0, ui.KeyEscape) {
				r.runCommand(c, ref, bc)
			}
		}
	})
}

func parseAnchor(s string, fallback ui.Anchor) ui.Anchor {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "top-left":
		return ui.AnchorTopLeft
	case "top":
		return ui.AnchorTop
	case "top-right":
		return ui.AnchorTopRight
	case "top-start":
		return ui.AnchorTopStart
	case "top-end":
		return ui.AnchorTopEnd
	case "bottom-left":
		return ui.AnchorBottomLeft
	case "bottom":
		return ui.AnchorBottom
	case "bottom-right":
		return ui.AnchorBottomRight
	case "bottom-start":
		return ui.AnchorBottomStart
	case "bottom-end":
		return ui.AnchorBottomEnd
	case "center":
		return ui.AnchorCenter
	case "left":
		return ui.AnchorLeft
	case "right":
		return ui.AnchorRight
	default:
		return fallback
	}
}

func (r *Renderer) renderIcon(c *ui.Context, node uidesc.DescNode, bc bindContext) {
	name := propString(node.Props, "name")
	if expr, ok := node.Bind["name"]; ok {
		if v, found := r.resolveBinding(expr, bc); found {
			name = stringify(v)
		}
	}
	icon := iconByName(name)
	if icon == nil {
		r.applyStyle(ui.Text(c, "•"), node, bc)
		return
	}
	r.applyStyle(ui.Icon(c, icon), node, bc)
}

func (r *Renderer) renderTextInput(c *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	bindExpr := node.Bind["value"]
	signalName := ""
	if strings.HasPrefix(bindExpr, "signal:") {
		signalName = strings.TrimPrefix(bindExpr, "signal:")
	}
	buf := r.inputBuffer(signalName, node.ID, path)
	if r.host != nil && signalName != "" {
		if current, ok := r.host.SignalValue(signalName); ok {
			if s, isString := current.(string); isString {
				if *buf != s {
					*buf = s
				}
			} else if current != nil {
				s := fmt.Sprint(current)
				if *buf != s {
					*buf = s
				}
			}
		}
	}
	plain, _ := node.Props["plain"].(bool)
	var base ui.Element
	if plain {
		base = ui.TextInputBase(c, buf).FocusRing(false)
	} else {
		base = ui.TextInput(c, buf)
	}
	el := r.applyStyle(base, node, bc)
	if autoFocus, _ := node.Props["autoFocus"].(bool); autoFocus {
		el = el.AutoFocus()
	}
	props := r.resolvedProps(node, bc)
	el.Placeholder(propString(props, "placeholder"))
	if password, _ := props["password"].(bool); password {
		el = el.Password()
	}
	if r.host != nil && signalName != "" {
		current, ok := r.host.SignalValue(signalName)
		curString := ""
		if ok && current != nil {
			curString = fmt.Sprint(current)
		}
		if *buf != curString {
			_ = r.host.SetSignalValue(signalName, *buf)
		}
	}
	if el.Submitted() {
		if ref, ok := node.On["submit"]; ok {
			r.runCommand(c, ref, bc)
		}
	}
}

func (r *Renderer) renderTextArea(c *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	bindExpr := node.Bind["value"]
	signalName := ""
	if strings.HasPrefix(bindExpr, "signal:") {
		signalName = strings.TrimPrefix(bindExpr, "signal:")
	}
	buf := r.inputBuffer(signalName, node.ID, path)
	if r.host != nil && signalName != "" {
		if current, ok := r.host.SignalValue(signalName); ok {
			if s, isString := current.(string); isString {
				if *buf != s {
					*buf = s
				}
			} else if current != nil {
				s := fmt.Sprint(current)
				if *buf != s {
					*buf = s
				}
			}
		}
	}
	plain, _ := node.Props["plain"].(bool)
	var base ui.Element
	if plain {
		base = ui.TextAreaBase(c, buf).FocusRing(false)
	} else {
		base = ui.TextArea(c, buf)
	}
	el := r.applyStyle(base, node, bc)
	props := r.resolvedProps(node, bc)
	el.Placeholder(propString(props, "placeholder"))
	minLines, maxLines := 1, 8
	if nums, ok := propNumbers(node.Props, "lines"); ok && len(nums) == 2 {
		minLines, maxLines = int(nums[0]), int(nums[1])
		if minLines < 1 {
			minLines = 1
		}
		if maxLines < minLines {
			maxLines = minLines
		}
	}
	el = el.Lines(minLines, maxLines)
	if anchorKey := propString(node.Props, "anchorKey"); anchorKey != "" && bc.anchors != nil {
		bc.anchors[anchorKey] = el
	}
	if r.host != nil && signalName != "" {
		current, ok := r.host.SignalValue(signalName)
		curString := ""
		if ok && current != nil {
			curString = fmt.Sprint(current)
		}
		if *buf != curString {
			_ = r.host.SetSignalValue(signalName, *buf)
		}
	}
	navGroup := propString(node.Props, "navGroup")
	submitRef, hasSubmit := node.On["submit"]
	bsRef, hasBS := node.On["backspaceEmpty"]
	bsWhenExpr := node.Bind["backspaceEmptyWhen"]
	if navGroup != "" || hasSubmit || hasBS {
		keyBC := bindContext{item: bc.item, hasItem: bc.hasItem, index: bc.index}
		el = el.OnTextKey(func(k ui.TextKey) bool {
			if navGroup != "" && k.Mods == 0 {
				if nav := r.navMenus[navGroup]; nav != nil && nav.open && len(nav.itemBCs) > 0 {
					switch k.Key {
					case ui.KeyDown:
						nav.activeIndex = (nav.activeIndex + 1) % len(nav.itemBCs)
						nav.scrollDirty = true
						return true
					case ui.KeyUp:
						nav.activeIndex = (nav.activeIndex - 1 + len(nav.itemBCs)) % len(nav.itemBCs)
						nav.scrollDirty = true
						return true
					case ui.KeyEnter, ui.KeyTab:
						idx := nav.activeIndex
						if idx < 0 {
							idx = 0
						} else if idx >= len(nav.itemBCs) {
							idx = len(nav.itemBCs) - 1
						}
						chosenBC := nav.itemBCs[idx]
						selectRef := nav.selectRef
						clearInput := nav.clearOnSelect
						nav.open = false
						if clearInput {
							k.SetText("")
							if r.host != nil && signalName != "" {
								_ = r.host.SetSignalValue(signalName, "")
							}
						}
						if strings.TrimSpace(selectRef.Command) != "" {
							r.runCommandDetached(selectRef, chosenBC)
						}
						return true
					}
				}
			}
			if hasBS && k.Key == ui.KeyBackspace && k.Mods == 0 && k.Text() == "" {
				allowed := true
				if bsWhenExpr != "" {
					v, ok := r.resolveBinding(bsWhenExpr, keyBC)
					allowed = ok && truthy(v)
				}
				if allowed {
					r.runCommandDetached(bsRef, keyBC)
					return true
				}
			}
			if hasSubmit && k.Key == ui.KeyEnter && k.Mods == 0 {
				if r.host != nil && signalName != "" {
					_ = r.host.SetSignalValue(signalName, k.Text())
				}
				r.runCommandDetached(submitRef, keyBC)
				return true
			}
			return false
		})
	}
}

func (r *Renderer) inputBuffer(signalName, nodeID, path string) *string {
	key := path + "|" + nodeID + "|" + signalName
	if strings.Trim(key, "|") == "" {
		key = "default"
	}
	if ptr, ok := r.inputs[key]; ok {
		return ptr
	}
	s := ""
	ptr := new(string)
	*ptr = s
	r.inputs[key] = ptr
	return ptr
}

func (r *Renderer) runCommand(c *ui.Context, ref uidesc.CommandRef, bc bindContext) {
	if r.host == nil || strings.TrimSpace(ref.Command) == "" {
		return
	}
	args := r.resolveArgs(ref.Args, bc)
	done := make(chan error, 1)
	go func() {
		_, err := r.host.ExecCommand(context.Background(), ref.Command, args)
		if err != nil {
			log.Printf("loomos: command %s failed: %v", ref.Command, err)
		}
		r.host.NotifyChange()
		done <- err
	}()
	// Give fast control-plane commands a tiny grace window so a single click
	// is reflected in the same frame; slow commands keep running off the UI
	// thread and publish state when they finish.
	select {
	case <-done:
	case <-time.After(2 * time.Millisecond):
	}
	c.Invalidate()
}

// runCommandDetached executes a command from a between-frame callback (such
// as TextArea Enter handling) without touching the frame's UI context.
func (r *Renderer) runCommandDetached(ref uidesc.CommandRef, bc bindContext) {
	if r.host == nil || strings.TrimSpace(ref.Command) == "" {
		return
	}
	args := r.resolveArgs(ref.Args, bc)
	go func() {
		_, err := r.host.ExecCommand(context.Background(), ref.Command, args)
		if err != nil {
			log.Printf("loomos: command %s failed: %v", ref.Command, err)
		}
		r.host.NotifyChange()
	}()
}

func (r *Renderer) resolveArgs(args []any, bc bindContext) []any {
	if len(args) == 0 {
		return args
	}
	out := make([]any, len(args))
	for i, arg := range args {
		out[i] = r.resolveArgValue(arg, bc)
	}
	return out
}

func (r *Renderer) resolveArgValue(v any, bc bindContext) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = r.resolveArgValue(item, bc)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = r.resolveArgValue(item, bc)
		}
		return out
	}
	s, ok := v.(string)
	if !ok {
		return v
	}
	trimmed := strings.TrimSpace(s)
	if !isBindingExpr(trimmed) {
		return v
	}
	if resolved, found := r.resolveBinding(trimmed, bc); found {
		return resolved
	}
	return v
}

func (r *Renderer) textValue(node uidesc.DescNode, bc bindContext) string {
	if expr, ok := node.Bind["text"]; ok {
		if v, found := r.resolveBinding(expr, bc); found {
			return stringify(v)
		}
	}
	return propString(node.Props, "text")
}

func (r *Renderer) truthyBinding(node uidesc.DescNode, bindProp, propName string, bc bindContext) bool {
	if expr, ok := node.Bind[bindProp]; ok {
		if v, found := r.resolveBinding(expr, bc); found {
			return truthy(v)
		}
	}
	if v, ok := node.Props[propName]; ok {
		return truthy(v)
	}
	return false
}

func (r *Renderer) itemsValue(node uidesc.DescNode, bc bindContext) []any {
	var value any
	if expr, ok := node.Bind["items"]; ok {
		value, _ = r.resolveBinding(expr, bc)
	} else if v, ok := node.Props["items"]; ok {
		value = v
	}
	return toAnySlice(value)
}

func toAnySlice(value any) []any {
	if value == nil {
		return nil
	}
	switch list := value.(type) {
	case []any:
		return list
	case []string:
		out := make([]any, len(list))
		for i := range list {
			out[i] = list[i]
		}
		return out
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func isBindingExpr(expr string) bool {
	trimmed := strings.TrimSpace(expr)
	return trimmed == "item" || trimmed == "index" || trimmed == "hover" || trimmed == "active" ||
		strings.HasPrefix(trimmed, "item:") ||
		strings.HasPrefix(trimmed, "item.") ||
		strings.HasPrefix(trimmed, "signal:") ||
		strings.HasPrefix(trimmed, "or:") ||
		strings.HasPrefix(trimmed, "and:") ||
		strings.HasPrefix(trimmed, "not:") ||
		strings.HasPrefix(trimmed, "eq:") ||
		strings.HasPrefix(trimmed, "prefix:") ||
		strings.HasPrefix(trimmed, "icontains:") ||
		strings.HasPrefix(trimmed, "nospace:") ||
		strings.HasPrefix(trimmed, "fuzzyfilter:")
}

func (r *Renderer) resolveBinding(expr string, bc bindContext) (any, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, false
	}
	if expr == "item" {
		if bc.hasItem {
			return bc.item, true
		}
		return nil, false
	}
	if strings.HasPrefix(expr, "item:") {
		if !bc.hasItem {
			return nil, false
		}
		return lookupField(bc.item, strings.TrimPrefix(expr, "item:"))
	}
	if strings.HasPrefix(expr, "item.") {
		if !bc.hasItem {
			return nil, false
		}
		return lookupField(bc.item, strings.TrimPrefix(expr, "item."))
	}
	if expr == "index" {
		return bc.index, true
	}
	if expr == "hover" {
		if bc.hasHover {
			return bc.hovered, true
		}
		return false, false
	}
	if expr == "active" {
		return bc.active, true
	}
	if strings.HasPrefix(expr, "eq:") {
		spec := strings.TrimPrefix(expr, "eq:")
		idx := strings.Index(spec, "=")
		if idx < 0 {
			return nil, false
		}
		lhs := strings.TrimSpace(spec[:idx])
		rhs := strings.TrimSpace(spec[idx+1:])
		lv, ok := r.resolveBinding(lhs, bc)
		if !ok {
			return false, false
		}
		var rv any = rhs
		if isBindingExpr(rhs) {
			if resolved, found := r.resolveBinding(rhs, bc); found {
				rv = resolved
			} else {
				return false, true
			}
		}
		return stringify(lv) == stringify(rv), true
	}
	if strings.HasPrefix(expr, "icontains:") {
		spec := strings.TrimPrefix(expr, "icontains:")
		idx := strings.Index(spec, "=")
		if idx < 0 {
			return nil, false
		}
		lhs := strings.TrimSpace(spec[:idx])
		rhs := strings.TrimSpace(spec[idx+1:])
		lv, ok := r.resolveBinding(lhs, bc)
		if !ok {
			return false, false
		}
		rv := rhs
		if isBindingExpr(rhs) {
			if resolved, found := r.resolveBinding(rhs, bc); found {
				rv = stringify(resolved)
			} else {
				return false, true
			}
		}
		return strings.Contains(strings.ToLower(stringify(lv)), strings.ToLower(rv)), true
	}
	if strings.HasPrefix(expr, "prefix:") {
		spec := strings.TrimPrefix(expr, "prefix:")
		idx := strings.Index(spec, "=")
		if idx < 0 {
			return nil, false
		}
		lhs := strings.TrimSpace(spec[:idx])
		rhs := strings.TrimSpace(spec[idx+1:])
		lv, ok := r.resolveBinding(lhs, bc)
		if !ok {
			return false, false
		}
		rv := rhs
		if isBindingExpr(rhs) {
			if resolved, found := r.resolveBinding(rhs, bc); found {
				rv = stringify(resolved)
			} else {
				return false, true
			}
		}
		return strings.HasPrefix(stringify(lv), rv), true
	}
	if strings.HasPrefix(expr, "not:") {
		v, ok := r.resolveBinding(strings.TrimPrefix(expr, "not:"), bc)
		if !ok {
			return true, true
		}
		return !truthy(v), true
	}
	if strings.HasPrefix(expr, "and:") {
		hasPart := false
		for _, part := range strings.Split(strings.TrimPrefix(expr, "and:"), "|") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			hasPart = true
			v, ok := r.resolveBinding(part, bc)
			if !ok || !truthy(v) {
				return false, true
			}
		}
		return hasPart, hasPart
	}
	if strings.HasPrefix(expr, "nospace:") {
		v, ok := r.resolveBinding(strings.TrimPrefix(expr, "nospace:"), bc)
		if !ok {
			return false, false
		}
		return !strings.ContainsAny(stringify(v), " \t\r\n"), true
	}
	if strings.HasPrefix(expr, "or:") {
		resolved := false
		for _, part := range strings.Split(strings.TrimPrefix(expr, "or:"), "|") {
			v, ok := r.resolveBinding(strings.TrimSpace(part), bc)
			if !ok {
				continue
			}
			resolved = true
			if truthy(v) {
				return true, true
			}
		}
		return false, resolved
	}
	if strings.HasPrefix(expr, "fuzzyfilter:") {
		parts := strings.Split(strings.TrimPrefix(expr, "fuzzyfilter:"), ",")
		var itemsExpr, primaryField, fallbackField, queryExpr string
		switch len(parts) {
		case 3:
			itemsExpr = strings.TrimSpace(parts[0])
			primaryField = strings.TrimSpace(parts[1])
			queryExpr = strings.TrimSpace(parts[2])
		case 4:
			itemsExpr = strings.TrimSpace(parts[0])
			primaryField = strings.TrimSpace(parts[1])
			fallbackField = strings.TrimSpace(parts[2])
			queryExpr = strings.TrimSpace(parts[3])
		default:
			return nil, false
		}
		itemsVal, ok := r.resolveBinding(itemsExpr, bc)
		if !ok {
			return []any{}, true
		}
		items := toAnySlice(itemsVal)
		queryStr := queryExpr
		if isBindingExpr(queryExpr) {
			if qv, qok := r.resolveBinding(queryExpr, bc); qok {
				queryStr = stringify(qv)
			} else {
				queryStr = ""
			}
		}
		return fuzzyFilterItems(items, primaryField, fallbackField, queryStr), true
	}
	if strings.HasPrefix(expr, "signal:") {
		if r.host == nil {
			return nil, false
		}
		return r.host.SignalValue(strings.TrimPrefix(expr, "signal:"))
	}
	return nil, false
}

func lookupField(item any, key string) (any, bool) {
	if item == nil {
		return nil, false
	}
	switch m := item.(type) {
	case map[string]any:
		v, ok := m[key]
		return v, ok
	case map[string]string:
		v, ok := m[key]
		return v, ok
	}
	rv := reflect.ValueOf(item)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
		v := rv.MapIndex(reflect.ValueOf(key).Convert(rv.Type().Key()))
		if v.IsValid() {
			return v.Interface(), true
		}
		return nil, false
	}
	if rv.Kind() == reflect.Struct {
		f := rv.FieldByName(key)
		if f.IsValid() && f.CanInterface() {
			return f.Interface(), true
		}
	}
	return nil, false
}

func truthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return rv.Len() > 0
	case reflect.Bool:
		return rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	}
	return true
}

func stringify(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func (r *Renderer) scrollFollowKey(node uidesc.DescNode, bc bindContext) string {
	if expr, ok := node.Bind["followEndKey"]; ok {
		if v, ok := r.resolveBinding(expr, bc); ok {
			return stringify(v)
		}
		return ""
	}
	return propString(node.Props, "followEndKey")
}

func (r *Renderer) followScrollSignature(c *ui.Context, node uidesc.DescNode, bc bindContext, path string) uint64 {
	h := fnv.New64a()
	if c != nil {
		w, height := c.Size()
		fmt.Fprintf(h, "size:%gx%g;", w, height)
	}
	r.writeSignature(h, node, bc, path)
	return h.Sum64()
}

func (r *Renderer) writeSignature(h hash.Hash64, node uidesc.DescNode, bc bindContext, path string) {
	fmt.Fprintf(h, "%s|%s|%s;", path, node.Type, node.ID)
	props := r.resolvedProps(node, bc)
	keys := make([]string, 0, len(props))
	for key := range props {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(h, "%s=", key)
		writeSignatureValue(h, props[key])
		_, _ = h.Write([]byte{0})
	}
	for _, key := range []string{"text", "value", "items"} {
		if _, ok := node.Bind[key]; !ok {
			continue
		}
		fmt.Fprintf(h, "%s:", key)
		if key == "items" {
			fmt.Fprintf(h, "%d", len(r.itemsValue(node, bc)))
		} else if v, ok := r.resolveBinding(node.Bind[key], bc); ok {
			writeSignatureValue(h, v)
		} else {
			_, _ = h.Write([]byte("<missing>"))
		}
		_, _ = h.Write([]byte{0})
	}
	if node.Type == uidesc.TypeShow {
		shown := r.truthyBinding(node, "when", "when", bc)
		fmt.Fprintf(h, "when:%t;", shown)
		if !shown {
			return
		}
	}
	if node.Type == uidesc.TypeFor {
		items := r.itemsValue(node, bc)
		for i, item := range items {
			childBC := bindContext{item: item, hasItem: true, index: i}
			childPath := fmt.Sprintf("%s[%d]", path, i)
			for j, child := range node.Children {
				r.writeSignature(h, child, childBC, fmt.Sprintf("%s/%s[%d]", childPath, child.Type, j))
			}
		}
		return
	}
	for i, child := range node.Children {
		r.writeSignature(h, child, bc, fmt.Sprintf("%s/%s[%d]", path, child.Type, i))
	}
}

func writeSignatureValue(h hash.Hash64, v any) {
	fmt.Fprintf(h, "%T:%v", v, v)
}

func nodeKey(node uidesc.DescNode, path string) string {
	if node.ID != "" {
		return "loomos:" + path + ":" + node.ID
	}
	return "loomos:" + path
}

const (
	marqueeStartDelay   = 350 * time.Millisecond
	marqueeEndPause     = 800 * time.Millisecond
	marqueeReturnPause  = 600 * time.Millisecond
	marqueeForwardSpeed = 36.0 // DIPs per second
	marqueeReturnSpeed  = 54.0 // DIPs per second
)

type marqueeStateKey struct{}

type marqueeState struct {
	hovering     bool
	startTime    time.Time
	text         string
	lastViewport float32
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func marqueeOffset(elapsed time.Duration, overflow float32) float32 {
	if elapsed <= 0 || overflow <= 0 {
		return 0
	}
	fwdDur := time.Duration(float64(overflow) / marqueeForwardSpeed * float64(time.Second))
	if fwdDur < time.Millisecond {
		fwdDur = time.Millisecond
	}
	retDur := time.Duration(float64(overflow) / marqueeReturnSpeed * float64(time.Second))
	if retDur < time.Millisecond {
		retDur = time.Millisecond
	}
	cycle := marqueeStartDelay + fwdDur + marqueeEndPause + retDur + marqueeReturnPause
	pos := elapsed % cycle
	if pos < marqueeStartDelay {
		return 0
	}
	pos -= marqueeStartDelay
	if pos < fwdDur {
		return overflow * float32(pos) / float32(fwdDur)
	}
	pos -= fwdDur
	if pos < marqueeEndPause {
		return overflow
	}
	pos -= marqueeEndPause
	if pos < retDur {
		return overflow * (1 - float32(pos)/float32(retDur))
	}
	return 0
}

func horizontalPadding(props map[string]any) float32 {
	if props == nil {
		return 0
	}
	if v, ok := propNumber(props, "padding"); ok {
		return 2 * v
	}
	if nums, ok := propNumbers(props, "padding"); ok {
		switch len(nums) {
		case 1:
			return 2 * nums[0]
		case 2, 3:
			return 2 * nums[1]
		case 4:
			return nums[1] + nums[3]
		}
	}
	return 0
}

func (r *Renderer) renderText(c *ui.Context, cc *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	if scrollOnHover, _ := node.Props["scrollOnHover"].(bool); scrollOnHover {
		r.renderHoverScrollText(c, cc, node, bc, path)
		return
	}
	text := r.textValue(node, bc)
	if singleLine, _ := node.Props["singleLine"].(bool); singleLine {
		text = sanitizeSingleLine(text)
	}
	r.applyStyle(ui.Text(cc, text), node, bc)
}

func (r *Renderer) renderHoverScrollText(c *ui.Context, cc *ui.Context, node uidesc.DescNode, bc bindContext, path string) {
	text := sanitizeSingleLine(r.textValue(node, bc))
	props := r.resolvedProps(node, bc)

	viewport := ui.Row(cc).ClipX().AlignItems(ui.Center)
	viewport = applyBoxLayoutProps(viewport, props)

	st := ui.Local(viewport, marqueeStateKey{}, func() marqueeState { return marqueeState{} })
	hovered := (bc.hasHover && bc.hovered) || viewport.Hovered()

	fontSize, _ := propNumber(props, "fontSize")
	weight := 0
	if bold, _ := props["bold"].(bool); bold {
		weight = 700
	}
	fullW, _ := c.MeasureText(0, ui.Span{Text: text, Size: fontSize, Weight: weight})
	viewportW := viewport.LayoutBounds().W
	innerW := viewportW - horizontalPadding(props)
	overflow := float32(0)
	if innerW > 0 && fullW > innerW+1 {
		overflow = fullW - innerW
	}

	now := c.Now()
	offset := float32(0)
	if hovered {
		entered := !st.hovering || st.text != text
		if entered {
			st.hovering = true
			st.startTime = now
			st.text = text
		}
		if entered || st.lastViewport != viewportW {
			st.lastViewport = viewportW
			if entered || overflow > 0 {
				c.AnimationFrame()
			}
		}
		if overflow > 0 {
			offset = marqueeOffset(now.Sub(st.startTime), overflow)
			c.AnimationFrame()
		}
	} else {
		st.hovering = false
		st.startTime = time.Time{}
		st.text = text
		st.lastViewport = viewportW
	}

	viewport.Children(func() {
		textCtx := c.Key(nodeKey(node, path) + ":text")
		el := ui.Text(textCtx, text)
		el = applyTextVisualProps(el, props)
		if hovered && overflow > 0 && offset > 0 {
			el = el.NoWrap().Shrink(0).Translate(-offset, 0)
		} else {
			el = el.SingleLine().MinWidth(0).Grow(1)
			if ell := propString(props, "ellipsis"); ell != "" {
				el = el.Ellipsis(ell)
			}
		}
	})
}

func (r *Renderer) resolvedProps(node uidesc.DescNode, bc bindContext) map[string]any {
	props := node.Props
	if len(node.Bind) > 0 {
		resolved := make(map[string]any, len(props)+len(node.Bind))
		for k, v := range props {
			resolved[k] = v
		}
		for k, expr := range node.Bind {
			switch k {
			case "text", "value", "items", "when":
				continue
			}
			if v, ok := r.resolveBinding(expr, bc); ok {
				resolved[k] = v
			}
		}
		props = resolved
	}
	return props
}

func applyBoxLayoutProps(el ui.Element, props map[string]any) ui.Element {
	if props == nil {
		return el
	}
	if v, ok := propNumber(props, "padding"); ok {
		el = el.Padding(v)
	} else if nums, ok := propNumbers(props, "padding"); ok {
		el = el.Padding(nums...)
	}
	if v, ok := propNumber(props, "margin"); ok {
		el = el.Margin(v)
	} else if nums, ok := propNumbers(props, "margin"); ok {
		el = el.Margin(nums...)
	}
	hasFlex := false
	if v, ok := propNumber(props, "flex"); ok {
		el = el.Grow(v)
		hasFlex = true
	}
	if v, ok := propNumber(props, "shrink"); ok {
		el = el.Shrink(v)
	}
	if v, ok := propNumber(props, "width"); ok {
		el = el.Width(v)
	}
	if v, ok := propNumber(props, "height"); ok {
		el = el.Height(v)
	}
	if v, ok := propNumber(props, "minHeight"); ok {
		el = el.MinHeight(v)
	}
	if v, ok := propNumber(props, "maxHeight"); ok {
		el = el.MaxHeight(v)
	}
	if v, ok := propNumber(props, "minWidth"); ok {
		el = el.MinWidth(v)
	} else if hasFlex {
		el = el.MinWidth(0)
	}
	if v, ok := propNumber(props, "maxWidth"); ok {
		el = el.MaxWidth(v)
	}
	return el
}

func applyTextVisualProps(el ui.Element, props map[string]any) ui.Element {
	if props == nil {
		return el
	}
	if v, ok := propNumber(props, "radius"); ok {
		el = el.Radius(v)
	} else if nums, ok := propNumbers(props, "radius"); ok && len(nums) == 4 {
		el = el.Radius(nums...)
	}
	if v, ok := propNumber(props, "fontSize"); ok {
		el = el.FontSize(v)
	}
	if s, ok := props["font"].(string); ok && s != "" {
		el = el.Font(s)
	}
	if v, ok := props["bold"].(bool); ok && v {
		el = el.Bold()
	}
	if v, ok := props["selectable"].(bool); ok && v {
		el = el.Selectable()
	}
	if s, ok := props["label"].(string); ok && s != "" {
		el = el.Label(s)
	}
	if s, ok := props["bg"].(string); ok {
		if color, ok := safeHex(s); ok {
			el = el.Background(color)
		}
	}
	if s, ok := props["color"].(string); ok {
		if color, ok := safeHex(s); ok {
			el = el.TextColor(color)
		}
	}
	return el
}

func (r *Renderer) applyStyle(el ui.Element, node uidesc.DescNode, bc bindContext) ui.Element {
	if !el.Valid() {
		return el
	}
	props := r.resolvedProps(node, bc)
	if props == nil {
		return el
	}
	if v, ok := propNumber(props, "padding"); ok {
		el = el.Padding(v)
	} else if nums, ok := propNumbers(props, "padding"); ok {
		el = el.Padding(nums...)
	}
	if v, ok := propNumber(props, "margin"); ok {
		el = el.Margin(v)
	} else if nums, ok := propNumbers(props, "margin"); ok {
		el = el.Margin(nums...)
	}
	if v, ok := propNumber(props, "gap"); ok {
		el = el.Gap(v)
	}
	if v, ok := props["wrap"].(bool); ok && v {
		el = el.Wrap()
	}
	if v, ok := propNumber(props, "flex"); ok {
		el = el.Grow(v)
	}
	if v, ok := propNumber(props, "shrink"); ok {
		el = el.Shrink(v)
	}
	if v, ok := propNumber(props, "width"); ok {
		el = el.Width(v)
	}
	if v, ok := propNumber(props, "height"); ok {
		el = el.Height(v)
	}
	if v, ok := propNumber(props, "minHeight"); ok {
		el = el.MinHeight(v)
	}
	if v, ok := propNumber(props, "maxHeight"); ok {
		el = el.MaxHeight(v)
	}
	if v, ok := propNumber(props, "minWidth"); ok {
		el = el.MinWidth(v)
	}
	if v, ok := propNumber(props, "maxWidth"); ok {
		el = el.MaxWidth(v)
	}
	if v, ok := propNumber(props, "radius"); ok {
		el = el.Radius(v)
	} else if nums, ok := propNumbers(props, "radius"); ok && len(nums) == 4 {
		el = el.Radius(nums...)
	}
	if v, ok := propNumber(props, "border"); ok {
		el = el.BorderWidth(v)
	}
	if s, ok := props["borderColor"].(string); ok {
		if color, ok := safeHex(s); ok {
			el = el.BorderColor(color)
		}
	}
	if v, ok := propNumber(props, "fontSize"); ok {
		el = el.FontSize(v)
	}
	if s, ok := props["font"].(string); ok && s != "" {
		el = el.Font(s)
	}
	if v, ok := props["bold"].(bool); ok && v {
		el = el.Bold()
	}
	if v, ok := props["selectable"].(bool); ok && v {
		el = el.Selectable()
	}
	if v, ok := props["singleLine"].(bool); ok && v {
		el = el.SingleLine()
	}
	if s, ok := props["ellipsis"].(string); ok && s != "" {
		el = el.Ellipsis(s)
	}
	if v, ok := props["noWrap"].(bool); ok && v {
		el = el.NoWrap()
	}
	if v, ok := props["clip"].(bool); ok && v {
		el = el.Clip()
	}
	if v, ok := props["clipX"].(bool); ok && v {
		el = el.ClipX()
	}
	if v, ok := props["keepFocus"].(bool); ok && v {
		el = el.KeepFocus()
	}
	if s, ok := props["label"].(string); ok && s != "" {
		el = el.Label(s)
	}
	if v, ok := props["fill"].(bool); ok && v {
		el = el.Fill()
	}
	if s, ok := props["align"].(string); ok {
		if align, ok := parseAlign(s); ok {
			el = el.AlignItems(align)
		}
	}
	if s, ok := props["justify"].(string); ok {
		if align, ok := parseAlign(s); ok {
			el = el.Justify(align)
		}
	}
	if s, ok := props["bg"].(string); ok {
		if color, ok := safeHex(s); ok {
			el = el.Background(color)
		}
	}
	if s, ok := props["color"].(string); ok {
		if color, ok := safeHex(s); ok {
			el = el.TextColor(color)
		}
	}
	return el
}

func parseAlign(s string) (ui.Align, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "start", "flex-start", "left", "top":
		return ui.Start, true
	case "center", "centre":
		return ui.Center, true
	case "end", "flex-end", "right", "bottom":
		return ui.End, true
	case "stretch":
		return ui.Stretch, true
	case "baseline":
		return ui.Baseline, true
	case "space-between":
		return ui.SpaceBetween, true
	case "space-around":
		return ui.SpaceAround, true
	case "space-evenly":
		return ui.SpaceEvenly, true
	default:
		return ui.Start, false
	}
}

func safeHex(s string) (color ui.Color, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	if strings.TrimSpace(s) == "" {
		return ui.Color{}, false
	}
	if !strings.HasPrefix(strings.TrimSpace(s), "#") {
		s = "#" + s
	}
	return ui.Hex(s), true
}

func propString(props map[string]any, key string) string {
	if props == nil {
		return ""
	}
	v, ok := props[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func propNumber(props map[string]any, key string) (float32, bool) {
	if props == nil {
		return 0, false
	}
	v, ok := props[key]
	if !ok {
		return 0, false
	}
	return toFloat32(v)
}

func propNumbers(props map[string]any, key string) ([]float32, bool) {
	if props == nil {
		return nil, false
	}
	v, ok := props[key]
	if !ok || v == nil {
		return nil, false
	}
	switch list := v.(type) {
	case []any:
		out := make([]float32, 0, len(list))
		for _, item := range list {
			f, ok := toFloat32(item)
			if !ok {
				return nil, false
			}
			out = append(out, f)
		}
		return out, true
	case []float64:
		out := make([]float32, len(list))
		for i := range list {
			out[i] = float32(list[i])
		}
		return out, true
	case []float32:
		return list, true
	case []int:
		out := make([]float32, len(list))
		for i := range list {
			out[i] = float32(list[i])
		}
		return out, true
	}
	return nil, false
}

func toFloat32(v any) (float32, bool) {
	switch n := v.(type) {
	case float32:
		return n, true
	case float64:
		return float32(n), true
	case int:
		return float32(n), true
	case int8:
		return float32(n), true
	case int16:
		return float32(n), true
	case int32:
		return float32(n), true
	case int64:
		return float32(n), true
	case uint:
		return float32(n), true
	case uint8:
		return float32(n), true
	case uint16:
		return float32(n), true
	case uint32:
		return float32(n), true
	case uint64:
		return float32(n), true
	}
	return 0, false
}
