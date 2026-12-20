package vm

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// Node is a lossless XML element: name and attribute prefixes (such as "valkyrie:vm" or
// "qemu:commandline") are kept as written, unknown elements survive every edit, and the
// order of children is preserved. Whitespace-only text is dropped and re-indented on output.
type Node struct {
	Name     string
	Attrs    []xml.Attr // Name.Space holds the prefix, as written
	Children []*Node
	Text     string // character data of a leaf element
}

func qname(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}

// ParseXML reads one document. DOCTYPEs and entity tricks are refused.
func ParseXML(data []byte) (*Node, error) {
	if len(data) > 1<<20 {
		return nil, errors.New("XML is larger than 1 MiB")
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	var stack []*Node
	var root *Node
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("Invalid XML: " + err.Error())
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &Node{Name: qname(t.Name)}
			for _, a := range t.Attr {
				n.Attrs = append(n.Attrs, xml.Attr{Name: a.Name, Value: a.Value})
			}
			if len(stack) == 0 {
				if root != nil {
					return nil, errors.New("Invalid XML: more than one root element")
				}
				root = n
			} else {
				p := stack[len(stack)-1]
				p.Children = append(p.Children, n)
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].Name != qname(t.Name) {
				return nil, errors.New("Invalid XML: mismatched </" + qname(t.Name) + ">")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 && strings.TrimSpace(string(t)) != "" {
				stack[len(stack)-1].Text += string(t)
			}
		case xml.Directive:
			return nil, errors.New("Invalid XML: <!DOCTYPE> and entity declarations are not allowed")
		}
	}
	if root == nil || len(stack) != 0 {
		return nil, errors.New("Invalid XML: incomplete document")
	}
	return root, nil
}

func (n *Node) write(b *bytes.Buffer, depth int) {
	pad := strings.Repeat("  ", depth)
	b.WriteString(pad + "<" + n.Name)
	for _, a := range n.Attrs {
		b.WriteString(" " + qname(a.Name) + `="`)
		xml.EscapeText(b, []byte(a.Value))
		b.WriteString(`"`)
	}
	switch {
	case len(n.Children) == 0 && n.Text == "":
		b.WriteString("/>\n")
	case len(n.Children) == 0:
		b.WriteString(">")
		xml.EscapeText(b, []byte(n.Text))
		b.WriteString("</" + n.Name + ">\n")
	default:
		b.WriteString(">\n")
		if t := strings.TrimSpace(n.Text); t != "" {
			b.WriteString(pad + "  ")
			xml.EscapeText(b, []byte(t))
			b.WriteString("\n")
		}
		for _, c := range n.Children {
			c.write(b, depth+1)
		}
		b.WriteString(pad + "</" + n.Name + ">\n")
	}
}

func (n *Node) String() string {
	var b bytes.Buffer
	n.write(&b, 0)
	return b.String()
}

func (n *Node) Attr(name string) string {
	for _, a := range n.Attrs {
		if qname(a.Name) == name {
			return a.Value
		}
	}
	return ""
}

func (n *Node) SetAttr(name, value string) *Node {
	for i, a := range n.Attrs {
		if qname(a.Name) == name {
			n.Attrs[i].Value = value
			return n
		}
	}
	space, local, ok := strings.Cut(name, ":")
	if !ok {
		space, local = "", name
	}
	n.Attrs = append(n.Attrs, xml.Attr{Name: xml.Name{Space: space, Local: local}, Value: value})
	return n
}

func (n *Node) DelAttr(name string) {
	out := n.Attrs[:0]
	for _, a := range n.Attrs {
		if qname(a.Name) != name {
			out = append(out, a)
		}
	}
	n.Attrs = out
}

// Find returns the first child with this name ("a/b" walks down).
func (n *Node) Find(path string) *Node {
	cur := n
	for _, part := range strings.Split(path, "/") {
		var next *Node
		for _, c := range cur.Children {
			if c.Name == part {
				next = c
				break
			}
		}
		if next == nil {
			return nil
		}
		cur = next
	}
	return cur
}

func (n *Node) All(name string) []*Node {
	var out []*Node
	for _, c := range n.Children {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

// Ensure returns the child (walking "a/b"), creating missing elements at the end.
func (n *Node) Ensure(path string) *Node {
	cur := n
	for _, part := range strings.Split(path, "/") {
		next := cur.Find(part)
		if next == nil {
			next = &Node{Name: part}
			cur.Children = append(cur.Children, next)
		}
		cur = next
	}
	return cur
}

func (n *Node) Add(c *Node) *Node { n.Children = append(n.Children, c); return c }

// Remove deletes these children (by identity).
func (n *Node) Remove(gone ...*Node) {
	out := n.Children[:0]
outer:
	for _, c := range n.Children {
		for _, g := range gone {
			if c == g {
				continue outer
			}
		}
		out = append(out, c)
	}
	n.Children = out
}

func (n *Node) RemoveAll(name string) { n.Remove(n.All(name)...) }

// El builds an element: El("disk", "type", "file", "device", "disk").
func El(name string, attrs ...string) *Node {
	n := &Node{Name: name}
	for i := 0; i+1 < len(attrs); i += 2 {
		n.SetAttr(attrs[i], attrs[i+1])
	}
	return n
}

func (n *Node) With(children ...*Node) *Node { n.Children = append(n.Children, children...); return n }
func (n *Node) WithText(t string) *Node      { n.Text = t; return n }

func (n *Node) Clone() *Node {
	c := &Node{Name: n.Name, Text: n.Text, Attrs: append([]xml.Attr(nil), n.Attrs...)}
	for _, ch := range n.Children {
		c.Children = append(c.Children, ch.Clone())
	}
	return c
}
