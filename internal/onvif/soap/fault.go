package soap

import (
	"fmt"
	"net/http"
)

// Fault is a SOAP fault with ONVIF subcodes.
type Fault struct {
	// Receiver is true for faults caused by the device (env:Receiver),
	// false for faults caused by the request (env:Sender).
	Receiver bool
	// Subcodes are ONVIF error codes from the ter namespace, outermost
	// first, for example "ter:InvalidArgVal", "ter:NoProfile".
	Subcodes []string
	Reason   string
}

func (f *Fault) Error() string {
	return fmt.Sprintf("SOAP fault %v: %s", f.Subcodes, f.Reason)
}

// HTTPStatus is the status code the fault is sent with (SOAP 1.2 HTTP
// binding: 400 for sender faults, 500 for receiver faults).
func (f *Fault) HTTPStatus() int {
	if f.Receiver {
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}

// Node renders the fault for a SOAP version.
func (f *Fault) Node(v Version) Node {
	if v == SOAP11 {
		code := "s:Client"
		if f.Receiver {
			code = "s:Server"
		}
		if len(f.Subcodes) > 0 {
			code = f.Subcodes[len(f.Subcodes)-1]
		}
		return El("s:Fault", Text("faultcode", code), Text("faultstring", f.Reason))
	}
	code := "s:Sender"
	if f.Receiver {
		code = "s:Receiver"
	}
	var sub *Node
	for i := len(f.Subcodes) - 1; i >= 0; i-- {
		n := El("s:Subcode", Text("s:Value", f.Subcodes[i]))
		if sub != nil {
			n = n.Add(*sub)
		}
		sub = &n
	}
	codeNode := El("s:Code", Text("s:Value", code))
	if sub != nil {
		codeNode = codeNode.Add(*sub)
	}
	return El("s:Fault", codeNode, El("s:Reason", Text("s:Text", f.Reason).Attr("xml:lang", "en")))
}

// Common ONVIF faults.

// NotAuthorized is sent when the WS-Security credentials are missing or
// wrong. Frigate's Add camera dialog retries with PasswordText on any fault.
func NotAuthorized() *Fault {
	return &Fault{Subcodes: []string{"ter:NotAuthorized"}, Reason: "The action requires authorization and the credentials are missing or wrong."}
}

// ActionNotSupported is sent for operations the bridge does not implement.
func ActionNotSupported(op string) *Fault {
	return &Fault{Receiver: true, Subcodes: []string{"ter:ActionNotSupported"}, Reason: "Operation not supported: " + op}
}

// WellFormed is sent for requests that are not well-formed SOAP.
func WellFormed(reason string) *Fault {
	return &Fault{Subcodes: []string{"ter:WellFormed"}, Reason: reason}
}

// InvalidArgVal is sent for an invalid argument, with an optional more
// specific subcode such as "ter:NoProfile".
func InvalidArgVal(detail, reason string) *Fault {
	sub := []string{"ter:InvalidArgVal"}
	if detail != "" {
		sub = append(sub, detail)
	}
	return &Fault{Subcodes: sub, Reason: reason}
}

// NoSuchService is sent by GetCapabilities for a category the device does
// not have.
func NoSuchService(reason string) *Fault {
	return &Fault{Receiver: true, Subcodes: []string{"ter:ActionNotSupported", "ter:NoSuchService"}, Reason: reason}
}

// Write sends a response envelope.
func Write(w http.ResponseWriter, v Version, status int, body Node) {
	w.Header().Set("Content-Type", v.ContentType())
	w.WriteHeader(status)
	w.Write(Envelope(v, body))
}

// WriteFault sends a fault.
func WriteFault(w http.ResponseWriter, v Version, f *Fault) {
	Write(w, v, f.HTTPStatus(), f.Node(v))
}
