package soap

import (
	"bytes"
	"encoding/xml"
	"strconv"
)

// Node is an XML element to be written. Names carry their prefix
// ("tt:Name"); the prefixes are declared on the envelope.
type Node struct {
	name     string
	attrs    [][2]string
	text     string
	hasText  bool
	children []Node
}

// El returns an element with child elements.
func El(name string, children ...Node) Node {
	return Node{name: name, children: children}
}

// Text returns an element with text content.
func Text(name, text string) Node {
	return Node{name: name, text: text, hasText: true}
}

// Bool returns an element holding an xs:boolean.
func Bool(name string, v bool) Node { return Text(name, strconv.FormatBool(v)) }

// Int returns an element holding an integer.
func Int(name string, v int) Node { return Text(name, strconv.Itoa(v)) }

// Float returns an element holding an xs:float.
func Float(name string, v float64) Node {
	return Text(name, strconv.FormatFloat(v, 'f', -1, 64))
}

// Attr returns the element with an attribute added.
func (n Node) Attr(name, value string) Node {
	n.attrs = append(append([][2]string(nil), n.attrs...), [2]string{name, value})
	return n
}

// Add returns the element with child elements appended.
func (n Node) Add(children ...Node) Node {
	n.children = append(append([]Node(nil), n.children...), children...)
	return n
}

// Name returns the element's prefixed name.
func (n Node) Name() string { return n.name }

// String renders the element (for tests and logs).
func (n Node) String() string {
	var b bytes.Buffer
	n.write(&b)
	return b.String()
}

func (n Node) write(b *bytes.Buffer) {
	b.WriteByte('<')
	b.WriteString(n.name)
	for _, a := range n.attrs {
		b.WriteByte(' ')
		b.WriteString(a[0])
		b.WriteString(`="`)
		xml.EscapeText(b, []byte(a[1]))
		b.WriteByte('"')
	}
	if !n.hasText && len(n.children) == 0 {
		b.WriteString("/>")
		return
	}
	b.WriteByte('>')
	if n.hasText {
		xml.EscapeText(b, []byte(n.text))
	}
	for _, c := range n.children {
		c.write(b)
	}
	b.WriteString("</")
	b.WriteString(n.name)
	b.WriteByte('>')
}
