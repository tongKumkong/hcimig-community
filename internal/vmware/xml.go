package vmware

import (
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// node is a minimal XML element tree. The vSphere API is deeply polymorphic
// (xsi:type everywhere), so responses are read into a generic tree and
// navigated by element name instead of being unmarshalled into fixed structs.
type node struct {
	Name    string            // local name
	XsiType string            // value of xsi:type without a prefix
	Attr    map[string]string // other attributes by local name (e.g. "type" of a MoRef)
	Text    string
	Kids    []*node
}

const xsiNS = "http://www.w3.org/2001/XMLSchema-instance"

func parseXML(r io.Reader) (*node, error) {
	d := xml.NewDecoder(r)
	var stack []*node
	var root *node
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{Name: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Local == "type" && (a.Name.Space == xsiNS || a.Name.Space == "xsi") {
					n.XsiType = stripPrefix(a.Value)
					continue
				}
				if n.Attr == nil {
					n.Attr = map[string]string{}
				}
				n.Attr[a.Name.Local] = a.Value
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.Kids = append(p.Kids, n)
			} else if root == nil {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text += string(t)
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("empty XML document")
	}
	return root, nil
}

func stripPrefix(s string) string {
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// child returns the first child with the local name, or nil.
func (n *node) child(name string) *node {
	if n == nil {
		return nil
	}
	for _, k := range n.Kids {
		if k.Name == name {
			return k
		}
	}
	return nil
}

// children returns all children with the local name.
func (n *node) children(name string) []*node {
	if n == nil {
		return nil
	}
	var out []*node
	for _, k := range n.Kids {
		if k.Name == name {
			out = append(out, k)
		}
	}
	return out
}

// path follows a chain of child names.
func (n *node) path(names ...string) *node {
	for _, nm := range names {
		n = n.child(nm)
		if n == nil {
			return nil
		}
	}
	return n
}

// str is the trimmed text of a descendant (or of n itself without names).
func (n *node) str(names ...string) string {
	n = n.path(names...)
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.Text)
}

func (n *node) int64(names ...string) int64 {
	v, _ := strconv.ParseInt(n.str(names...), 10, 64)
	return v
}

func (n *node) bool(names ...string) bool {
	return n.str(names...) == "true"
}

// typ is the xsi:type of the node, falling back to its element name.
func (n *node) typ() string {
	if n == nil {
		return ""
	}
	if n.XsiType != "" {
		return n.XsiType
	}
	return n.Name
}

// moRef is a managed object reference.
type moRef struct {
	Type  string
	Value string
}

func (n *node) ref() moRef {
	if n == nil {
		return moRef{}
	}
	return moRef{Type: n.Attr["type"], Value: strings.TrimSpace(n.Text)}
}

func (r moRef) xml(elem string) string {
	return "<" + elem + ` type="` + esc(r.Type) + `">` + esc(r.Value) + "</" + elem + ">"
}

func (r moRef) String() string { return r.Type + ":" + r.Value }

// esc escapes text for element content and attribute values.
func esc(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return strings.ReplaceAll(b.String(), `"`, "&#34;")
}

func tag(name, value string) string { return "<" + name + ">" + esc(value) + "</" + name + ">" }
