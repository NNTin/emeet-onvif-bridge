// Package soap reads SOAP requests and writes SOAP responses and faults for
// the ONVIF services. It supports SOAP 1.2 (what ONVIF specifies and what
// Frigate's client sends) and answers SOAP 1.1 requests in kind.
package soap

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/wsse"
)

// XML namespaces.
const (
	NsSOAP12 = "http://www.w3.org/2003/05/soap-envelope"
	NsSOAP11 = "http://schemas.xmlsoap.org/soap/envelope/"
	NsTT     = "http://www.onvif.org/ver10/schema"
	NsTDS    = "http://www.onvif.org/ver10/device/wsdl"
	NsTRT    = "http://www.onvif.org/ver10/media/wsdl"
	NsTPTZ   = "http://www.onvif.org/ver20/ptz/wsdl"
	NsTER    = "http://www.onvif.org/ver10/error"
)

// Version is the SOAP version of a message.
type Version int

// SOAP versions.
const (
	SOAP12 Version = 12
	SOAP11 Version = 11
)

// ContentType is the HTTP Content-Type of a message of this version.
func (v Version) ContentType() string {
	if v == SOAP11 {
		return "text/xml; charset=utf-8"
	}
	return "application/soap+xml; charset=utf-8"
}

func (v Version) namespace() string {
	if v == SOAP11 {
		return NsSOAP11
	}
	return NsSOAP12
}

// Request is a parsed SOAP request.
type Request struct {
	Version Version
	// Operation is the name of the first element in the body, for example
	// {http://www.onvif.org/ver10/device/wsdl}GetCapabilities.
	Operation xml.Name
	// Security is the wsse:Security header, nil when there is none.
	Security *wsse.Security

	data []byte
}

// ErrMalformed is returned for a document that is not a SOAP request.
var ErrMalformed = errors.New("malformed SOAP request")

// Parse reads a SOAP envelope: its version, the WS-Security header and the
// name of the operation in the body. The whole document must be well-formed.
func Parse(data []byte) (*Request, error) {
	req := &Request{data: data}
	dec := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	section := "" // "Header" or "Body" while inside one
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if req.Operation.Local == "" {
				return nil, fmt.Errorf("%w: no operation in the body", ErrMalformed)
			}
			if depth != 0 {
				return nil, fmt.Errorf("%w: unexpected end of document", ErrMalformed)
			}
			return req, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch depth {
			case 0:
				switch {
				case t.Name.Local != "Envelope":
					return nil, fmt.Errorf("%w: root element is %s, not Envelope", ErrMalformed, t.Name.Local)
				case t.Name.Space == NsSOAP12:
					req.Version = SOAP12
				case t.Name.Space == NsSOAP11:
					req.Version = SOAP11
				default:
					return nil, fmt.Errorf("%w: unknown envelope namespace %q", ErrMalformed, t.Name.Space)
				}
			case 1:
				if t.Name.Space == req.Version.namespace() {
					section = t.Name.Local
				}
			case 2:
				switch section {
				case "Header":
					if t.Name.Space == wsse.NsWSSE && t.Name.Local == "Security" {
						sec := &wsse.Security{}
						if err := dec.DecodeElement(sec, &t); err != nil {
							return nil, fmt.Errorf("%w: Security header: %v", ErrMalformed, err)
						}
						req.Security = sec
						continue // DecodeElement consumed the end element
					}
				case "Body":
					// The first element is the operation; the rest of the
					// document is still read to check it is well-formed.
					if req.Operation.Local == "" {
						req.Operation = t.Name
					}
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				section = ""
			}
		}
	}
}

// Decode decodes the operation element of the body into v.
func (r *Request) Decode(v any) error {
	dec := xml.NewDecoder(bytes.NewReader(r.data))
	depth := 0
	inBody := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 1 && t.Name.Local == "Body" && t.Name.Space == r.Version.namespace() {
				inBody = true
			}
			if depth == 2 && inBody {
				if err := dec.DecodeElement(v, &t); err != nil {
					return fmt.Errorf("%w: %s: %v", ErrMalformed, t.Name.Local, err)
				}
				return nil
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
}

// envelopeNamespaces are declared on every response envelope.
var envelopeNamespaces = [][2]string{
	{"xmlns:tt", NsTT},
	{"xmlns:tds", NsTDS},
	{"xmlns:trt", NsTRT},
	{"xmlns:tptz", NsTPTZ},
	{"xmlns:ter", NsTER},
}

// Envelope wraps a body element in a SOAP envelope of the given version.
func Envelope(v Version, body Node) []byte {
	env := El("s:Envelope", El("s:Body", body)).Attr("xmlns:s", v.namespace())
	for _, ns := range envelopeNamespaces {
		env = env.Attr(ns[0], ns[1])
	}
	var b bytes.Buffer
	b.WriteString(xml.Header)
	env.write(&b)
	return b.Bytes()
}
