package onvif

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
)

// onvifVersion is the ONVIF version the services report.
var onvifVersion = struct{ Major, Minor int }{2, 60}

func (s *Server) registerDevice() {
	s.services = append(s.services, service{
		namespace:           soap.NsTDS,
		path:                DevicePath,
		category:            "Device",
		capability:          deviceCapability,
		serviceCapabilities: deviceServiceCapabilities,
	})
	ns := soap.NsTDS
	// GetSystemDateAndTime is answered without authentication (ONVIF Core,
	// "pre-auth"): clients read the device clock before they log in.
	s.handle(ns, "GetSystemDateAndTime", true, s.getSystemDateAndTime)
	s.handle(ns, "GetCapabilities", false, s.getCapabilities)
	s.handle(ns, "GetServices", false, s.getServices)
	s.handle(ns, "GetServiceCapabilities", false, func(c *call) (soap.Node, error) {
		return soap.El("tds:GetServiceCapabilitiesResponse", deviceServiceCapabilities(c)), nil
	})
	s.handle(ns, "GetDeviceInformation", false, s.getDeviceInformation)
	s.handle(ns, "GetScopes", false, s.getScopes)
	s.handle(ns, "GetHostname", false, s.getHostname)
	s.handle(ns, "GetNetworkInterfaces", false, s.getNetworkInterfaces)
}

func dateTimeNode(name string, t time.Time) soap.Node {
	return soap.El(name,
		soap.El("tt:Time", soap.Int("tt:Hour", t.Hour()), soap.Int("tt:Minute", t.Minute()), soap.Int("tt:Second", t.Second())),
		soap.El("tt:Date", soap.Int("tt:Year", t.Year()), soap.Int("tt:Month", int(t.Month())), soap.Int("tt:Day", t.Day())),
	)
}

func (s *Server) getSystemDateAndTime(_ *call) (soap.Node, error) {
	now := s.now().UTC()
	return soap.El("tds:GetSystemDateAndTimeResponse",
		soap.El("tds:SystemDateAndTime",
			soap.Text("tt:DateTimeType", "NTP"),
			soap.Bool("tt:DaylightSavings", false),
			soap.El("tt:TimeZone", soap.Text("tt:TZ", "UTC0")),
			dateTimeNode("tt:UTCDateTime", now),
			dateTimeNode("tt:LocalDateTime", now),
		),
	), nil
}

func deviceCapability(c *call) soap.Node {
	return soap.El("tt:Device",
		soap.Text("tt:XAddr", c.serviceURL(DevicePath)),
		soap.El("tt:Network",
			soap.Bool("tt:IPFilter", false),
			soap.Bool("tt:ZeroConfiguration", false),
			soap.Bool("tt:IPVersion6", false),
			soap.Bool("tt:DynDNS", false),
		),
		soap.El("tt:System",
			soap.Bool("tt:DiscoveryResolve", false),
			soap.Bool("tt:DiscoveryBye", false),
			soap.Bool("tt:RemoteDiscovery", false),
			soap.Bool("tt:SystemBackup", false),
			soap.Bool("tt:SystemLogging", false),
			soap.Bool("tt:FirmwareUpgrade", false),
			soap.El("tt:SupportedVersions", soap.Int("tt:Major", onvifVersion.Major), soap.Int("tt:Minor", onvifVersion.Minor)),
		),
		soap.El("tt:IO", soap.Int("tt:InputConnectors", 0), soap.Int("tt:RelayOutputs", 0)),
		soap.El("tt:Security",
			soap.Bool("tt:TLS1.1", false),
			soap.Bool("tt:TLS1.2", false),
			soap.Bool("tt:OnboardKeyGeneration", false),
			soap.Bool("tt:AccessPolicyConfig", false),
			soap.Bool("tt:X.509Token", false),
			soap.Bool("tt:SAMLToken", false),
			soap.Bool("tt:KerberosToken", false),
			soap.Bool("tt:RELToken", false),
		),
	)
}

func deviceServiceCapabilities(_ *call) soap.Node {
	return soap.El("tds:Capabilities",
		soap.El("tds:Network").
			Attr("IPFilter", "false").Attr("ZeroConfiguration", "false").Attr("IPVersion6", "false").
			Attr("DynDNS", "false").Attr("Dot11Configuration", "false").Attr("HostnameFromDHCP", "false").
			Attr("NTP", "0"),
		soap.El("tds:Security").
			Attr("TLS1.0", "false").Attr("TLS1.1", "false").Attr("TLS1.2", "false").
			Attr("OnboardKeyGeneration", "false").Attr("AccessPolicyConfig", "false").
			Attr("DefaultAccessPolicy", "false").Attr("Dot1X", "false").Attr("RemoteUserHandling", "false").
			Attr("X.509Token", "false").Attr("SAMLToken", "false").Attr("KerberosToken", "false").
			Attr("UsernameToken", "true").Attr("HttpDigest", "false").Attr("RELToken", "false"),
		soap.El("tds:System").
			Attr("DiscoveryResolve", "false").Attr("DiscoveryBye", "false").Attr("RemoteDiscovery", "false").
			Attr("SystemBackup", "false").Attr("SystemLogging", "false").Attr("FirmwareUpgrade", "false").
			Attr("HttpFirmwareUpgrade", "false").Attr("HttpSystemBackup", "false").
			Attr("HttpSystemLogging", "false").Attr("HttpSupportInformation", "false"),
	)
}

// getCapabilities answers GetCapabilities. Categories: All (or none),
// Device, Media, PTZ; Analytics, Events and Imaging are not offered.
func (s *Server) getCapabilities(c *call) (soap.Node, error) {
	var req struct {
		Category []string `xml:"http://www.onvif.org/ver10/device/wsdl Category"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	want := map[string]bool{}
	for _, cat := range req.Category {
		want[strings.TrimSpace(cat)] = true
	}
	all := len(want) == 0 || want["All"]
	caps := soap.El("tds:Capabilities")
	found := false
	for _, svc := range s.services {
		if svc.capability == nil || !(all || want[svc.category]) {
			continue
		}
		caps = caps.Add(svc.capability(c))
		found = true
	}
	if !found {
		return soap.Node{}, soap.NoSuchService("the device offers none of the requested capability categories")
	}
	return soap.El("tds:GetCapabilitiesResponse", caps), nil
}

func (s *Server) getServices(c *call) (soap.Node, error) {
	var req struct {
		IncludeCapability bool `xml:"http://www.onvif.org/ver10/device/wsdl IncludeCapability"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	resp := soap.El("tds:GetServicesResponse")
	for _, svc := range s.services {
		n := soap.El("tds:Service",
			soap.Text("tds:Namespace", svc.namespace),
			soap.Text("tds:XAddr", c.serviceURL(svc.path)),
		)
		if req.IncludeCapability && svc.serviceCapabilities != nil {
			n = n.Add(soap.El("tds:Capabilities", svc.serviceCapabilities(c)))
		}
		n = n.Add(soap.El("tds:Version", soap.Int("tt:Major", onvifVersion.Major), soap.Int("tt:Minor", onvifVersion.Minor)))
		resp = resp.Add(n)
	}
	return resp, nil
}

func (s *Server) getDeviceInformation(c *call) (soap.Node, error) {
	model := "PIXY"
	firmware := "emeet-onvif-bridge " + s.opts.BridgeVersion
	if s.opts.Pixyd != nil {
		ctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
		defer cancel()
		if st, err := s.opts.Pixyd.Status(ctx); err == nil {
			if st.Model != "" {
				model = st.Model
			}
			firmware += ", emeet-pixyd " + st.Version
		} else {
			s.log.Debug("onvif: emeet-pixyd status unavailable for GetDeviceInformation", "error", err)
		}
	}
	serial := s.opts.SerialNumber
	if serial == "" {
		serial = s.opts.Hostname
	}
	return soap.El("tds:GetDeviceInformationResponse",
		soap.Text("tds:Manufacturer", "EMEET"),
		soap.Text("tds:Model", model),
		soap.Text("tds:FirmwareVersion", firmware),
		soap.Text("tds:SerialNumber", serial),
		soap.Text("tds:HardwareId", "emeet-pixy"),
	), nil
}

func (s *Server) scopes() []string {
	scopes := []string{
		"onvif://www.onvif.org/type/video_encoder",
		"onvif://www.onvif.org/Profile/Streaming",
		"onvif://www.onvif.org/name/EMEET_PIXY",
		"onvif://www.onvif.org/hardware/PIXY",
	}
	if s.hasService(soap.NsTPTZ) {
		scopes = append(scopes, "onvif://www.onvif.org/type/ptz")
	}
	return scopes
}

func (s *Server) hasService(ns string) bool {
	for _, svc := range s.services {
		if svc.namespace == ns {
			return true
		}
	}
	return false
}

func (s *Server) getScopes(_ *call) (soap.Node, error) {
	resp := soap.El("tds:GetScopesResponse")
	for _, sc := range s.scopes() {
		resp = resp.Add(soap.El("tds:Scopes", soap.Text("tt:ScopeDef", "Fixed"), soap.Text("tt:ScopeItem", sc)))
	}
	return resp, nil
}

func (s *Server) getHostname(_ *call) (soap.Node, error) {
	return soap.El("tds:GetHostnameResponse",
		soap.El("tds:HostnameInformation", soap.Bool("tt:FromDHCP", false), soap.Text("tt:Name", s.opts.Hostname)),
	), nil
}

// getNetworkInterfaces reports the interface the client reached the bridge
// on, with the address in use.
func (s *Server) getNetworkInterfaces(c *call) (soap.Node, error) {
	name, mac, mtu, prefix := "eth0", "00:00:00:00:00:00", 1500, 24
	ip := c.localIP()
	if ifaces, err := net.Interfaces(); err == nil && ip != nil {
	search:
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
					name, mtu = iface.Name, iface.MTU
					if len(iface.HardwareAddr) > 0 {
						mac = iface.HardwareAddr.String()
					}
					prefix, _ = n.Mask.Size()
					break search
				}
			}
		}
	}
	addr := c.host
	if ip != nil && ip.To4() != nil {
		addr = ip.String()
	}
	return soap.El("tds:GetNetworkInterfacesResponse",
		soap.El("tds:NetworkInterfaces",
			soap.Bool("tt:Enabled", true),
			soap.El("tt:Info", soap.Text("tt:Name", name), soap.Text("tt:HwAddress", mac), soap.Int("tt:MTU", mtu)),
			soap.El("tt:IPv4",
				soap.Bool("tt:Enabled", true),
				soap.El("tt:Config",
					soap.El("tt:Manual", soap.Text("tt:Address", addr), soap.Int("tt:PrefixLength", prefix)),
					soap.Bool("tt:DHCP", false),
				),
			),
		).Attr("token", name),
	), nil
}
