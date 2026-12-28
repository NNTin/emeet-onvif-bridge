package soap

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
)

// zeepRequest is shaped like the requests onvif-zeep-async sends: prefixes
// declared on the envelope, WS-Addressing and WS-Security headers.
const zeepRequest = `<?xml version='1.0' encoding='utf-8'?>
<soap-env:Envelope xmlns:soap-env="http://www.w3.org/2003/05/soap-envelope" xmlns:ns0="http://www.onvif.org/ver10/media/wsdl" xmlns:ns1="http://www.onvif.org/ver10/schema">
<soap-env:Header>
<wsse:Security xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd">
<wsse:UsernameToken><wsse:Username>onvif</wsse:Username>
<wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">abc=</wsse:Password>
<wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">bm9uY2U=</wsse:Nonce>
<wsu:Created xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">2026-12-28T15:00:00+00:00</wsu:Created>
</wsse:UsernameToken></wsse:Security>
<wsa:Action xmlns:wsa="http://www.w3.org/2005/08/addressing">http://www.onvif.org/ver10/media/wsdl/GetStreamUri</wsa:Action>
</soap-env:Header>
<soap-env:Body><ns0:GetStreamUri><ns0:StreamSetup><ns1:Stream>RTP-Unicast</ns1:Stream><ns1:Transport><ns1:Protocol>RTSP</ns1:Protocol></ns1:Transport></ns0:StreamSetup><ns0:ProfileToken>profile_1</ns0:ProfileToken></ns0:GetStreamUri></soap-env:Body>
</soap-env:Envelope>`

func TestParseZeepRequest(t *testing.T) {
	r, err := Parse([]byte(zeepRequest))
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != SOAP12 || r.Operation != (xml.Name{Space: NsTRT, Local: "GetStreamUri"}) {
		t.Errorf("request = %+v", r)
	}
	if r.Security == nil || r.Security.UsernameToken == nil {
		t.Fatal("no UsernameToken")
	}
	tok := r.Security.UsernameToken
	if tok.Username != "onvif" || tok.Nonce.Value != "bm9uY2U=" || tok.Created != "2026-12-28T15:00:00+00:00" ||
		!strings.HasSuffix(tok.Password.Type, "#PasswordDigest") {
		t.Errorf("token = %+v", tok)
	}
	var req struct {
		StreamSetup struct {
			Stream    string `xml:"http://www.onvif.org/ver10/schema Stream"`
			Transport struct {
				Protocol string `xml:"http://www.onvif.org/ver10/schema Protocol"`
			} `xml:"http://www.onvif.org/ver10/schema Transport"`
		} `xml:"http://www.onvif.org/ver10/media/wsdl StreamSetup"`
		ProfileToken string `xml:"http://www.onvif.org/ver10/media/wsdl ProfileToken"`
	}
	if err := r.Decode(&req); err != nil {
		t.Fatal(err)
	}
	if req.ProfileToken != "profile_1" || req.StreamSetup.Stream != "RTP-Unicast" || req.StreamSetup.Transport.Protocol != "RTSP" {
		t.Errorf("decoded = %+v", req)
	}
}

func TestParseSOAP11WithoutHeader(t *testing.T) {
	r, err := Parse([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><GetSystemDateAndTime xmlns="http://www.onvif.org/ver10/device/wsdl"/></s:Body></s:Envelope>`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != SOAP11 || r.Operation.Local != "GetSystemDateAndTime" || r.Operation.Space != NsTDS || r.Security != nil {
		t.Errorf("request = %+v", r)
	}
}

func TestParseMalformed(t *testing.T) {
	for _, doc := range []string{
		``,
		`not xml`,
		`<html/>`,
		`<s:Envelope xmlns:s="urn:other"><s:Body><x/></s:Body></s:Envelope>`,
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body></s:Body></s:Envelope>`,
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><a>`,
	} {
		if _, err := Parse([]byte(doc)); !errors.Is(err, ErrMalformed) {
			t.Errorf("Parse(%q) err = %v", doc, err)
		}
	}
}

func TestEnvelopeEscapes(t *testing.T) {
	out := string(Envelope(SOAP12, Text("tt:Name", `a<b & "c"`).Attr("token", `x"y`)))
	if !strings.Contains(out, `<tt:Name token="x&#34;y">a&lt;b &amp; &#34;c&#34;</tt:Name>`) {
		t.Errorf("envelope = %s", out)
	}
	if !strings.Contains(out, `xmlns:s="http://www.w3.org/2003/05/soap-envelope"`) || !strings.Contains(out, `xmlns:tt="`+NsTT+`"`) {
		t.Errorf("namespaces missing: %s", out)
	}
	// The result must be well-formed XML.
	if err := xml.Unmarshal([]byte(out), new(struct{})); err != nil {
		t.Errorf("not well-formed: %v", err)
	}
}

func TestFaultSOAP12(t *testing.T) {
	f := InvalidArgVal("ter:NoProfile", "no such profile")
	out := f.Node(SOAP12).String()
	want := `<s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>ter:InvalidArgVal</s:Value>` +
		`<s:Subcode><s:Value>ter:NoProfile</s:Value></s:Subcode></s:Subcode></s:Code>` +
		`<s:Reason><s:Text xml:lang="en">no such profile</s:Text></s:Reason></s:Fault>`
	if out != want {
		t.Errorf("fault =\n%s\nwant\n%s", out, want)
	}
	if f.HTTPStatus() != 400 || ActionNotSupported("X").HTTPStatus() != 500 {
		t.Error("wrong HTTP status")
	}
}

func TestFaultSOAP11(t *testing.T) {
	out := NotAuthorized().Node(SOAP11).String()
	if !strings.Contains(out, "<faultcode>ter:NotAuthorized</faultcode>") {
		t.Errorf("fault = %s", out)
	}
}
