package onvif

import (
	"net"
	"strconv"
	"strings"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
)

// Tokens of the single media profile and its configurations.
const (
	ProfileToken      = "profile_1"
	VideoSourceToken  = "video_source_1"
	VideoSourceConfig = "video_source_config_1"
	VideoEncoderToken = "video_encoder_config_1"
)

func (s *Server) registerMedia() {
	s.services = append(s.services, service{
		namespace:           soap.NsTRT,
		path:                MediaPath,
		category:            "Media",
		capability:          mediaCapability,
		serviceCapabilities: mediaServiceCapabilities,
	})
	ns := soap.NsTRT
	s.handle(ns, "GetServiceCapabilities", false, func(c *call) (soap.Node, error) {
		return soap.El("trt:GetServiceCapabilitiesResponse", mediaServiceCapabilities(c)), nil
	})
	s.handle(ns, "GetProfiles", false, func(c *call) (soap.Node, error) {
		return soap.El("trt:GetProfilesResponse", s.profile("trt:Profiles")), nil
	})
	s.handle(ns, "GetProfile", false, s.getProfile)
	s.handle(ns, "GetVideoSources", false, func(c *call) (soap.Node, error) {
		return soap.El("trt:GetVideoSourcesResponse", s.videoSource()), nil
	})
	s.handle(ns, "GetVideoSourceConfigurations", false, func(c *call) (soap.Node, error) {
		return soap.El("trt:GetVideoSourceConfigurationsResponse", s.videoSourceConfiguration("trt:Configurations")), nil
	})
	s.handle(ns, "GetVideoSourceConfiguration", false, s.getVideoSourceConfiguration)
	s.handle(ns, "GetVideoEncoderConfigurations", false, func(c *call) (soap.Node, error) {
		return soap.El("trt:GetVideoEncoderConfigurationsResponse", s.videoEncoderConfiguration("trt:Configurations")), nil
	})
	s.handle(ns, "GetVideoEncoderConfiguration", false, s.getVideoEncoderConfiguration)
	s.handle(ns, "GetStreamUri", false, s.getStreamURI)
	s.handle(ns, "GetSnapshotUri", false, s.getSnapshotURI)
}

func mediaCapability(c *call) soap.Node {
	return soap.El("tt:Media",
		soap.Text("tt:XAddr", c.serviceURL(MediaPath)),
		soap.El("tt:StreamingCapabilities",
			soap.Bool("tt:RTPMulticast", false),
			soap.Bool("tt:RTP_TCP", true),
			soap.Bool("tt:RTP_RTSP_TCP", true),
		),
	)
}

func mediaServiceCapabilities(c *call) soap.Node {
	return soap.El("trt:Capabilities",
		soap.El("trt:ProfileCapabilities").Attr("MaximumNumberOfProfiles", "1"),
		soap.El("trt:StreamingCapabilities").
			Attr("RTPMulticast", "false").Attr("RTP_TCP", "true").Attr("RTP_RTSP_TCP", "true").
			Attr("NonAggregateControl", "false").Attr("NoRTSPStreaming", "false"),
	).Attr("SnapshotUri", strconv.FormatBool(c.srv.snapshots())).Attr("Rotation", "false").Attr("VideoSourceMode", "false").Attr("OSD", "false")
}

// profile renders the single media profile under the given element name.
func (s *Server) profile(name string) soap.Node {
	p := soap.El(name,
		soap.Text("tt:Name", "PIXY"),
		s.videoSourceConfiguration("tt:VideoSourceConfiguration"),
		s.videoEncoderConfiguration("tt:VideoEncoderConfiguration"),
	).Attr("token", ProfileToken).Attr("fixed", "true")
	for _, extra := range s.profileExtras {
		p = p.Add(extra())
	}
	return p
}

func (s *Server) videoSource() soap.Node {
	v := s.opts.Video
	return soap.El("trt:VideoSources",
		soap.Float("tt:Framerate", float64(v.FrameRate)),
		soap.El("tt:Resolution", soap.Int("tt:Width", v.Width), soap.Int("tt:Height", v.Height)),
	).Attr("token", VideoSourceToken)
}

func (s *Server) videoSourceConfiguration(name string) soap.Node {
	v := s.opts.Video
	return soap.El(name,
		soap.Text("tt:Name", "PIXY video source"),
		soap.Int("tt:UseCount", 1),
		soap.Text("tt:SourceToken", VideoSourceToken),
		soap.El("tt:Bounds").Attr("x", "0").Attr("y", "0").
			Attr("width", itoa(v.Width)).Attr("height", itoa(v.Height)),
	).Attr("token", VideoSourceConfig)
}

// videoEncoderConfiguration describes the stream go2rtc serves: pixyd's
// MJPEG passed through as RTSP (JPEG over RTP).
func (s *Server) videoEncoderConfiguration(name string) soap.Node {
	v := s.opts.Video
	return soap.El(name,
		soap.Text("tt:Name", "PIXY MJPEG"),
		soap.Int("tt:UseCount", 1),
		soap.Text("tt:Encoding", "JPEG"),
		soap.El("tt:Resolution", soap.Int("tt:Width", v.Width), soap.Int("tt:Height", v.Height)),
		soap.Float("tt:Quality", 5),
		soap.El("tt:RateControl",
			soap.Int("tt:FrameRateLimit", v.FrameRate),
			soap.Int("tt:EncodingInterval", 1),
			soap.Int("tt:BitrateLimit", 0),
		),
		soap.El("tt:Multicast",
			soap.El("tt:Address", soap.Text("tt:Type", "IPv4"), soap.Text("tt:IPv4Address", "0.0.0.0")),
			soap.Int("tt:Port", 0),
			soap.Int("tt:TTL", 0),
			soap.Bool("tt:AutoStart", false),
		),
		soap.Text("tt:SessionTimeout", "PT60S"),
	).Attr("token", VideoEncoderToken)
}

func noProfile(token string) error {
	return soap.InvalidArgVal("ter:NoProfile", "no media profile with token "+token)
}

func noConfig(token string) error {
	return soap.InvalidArgVal("ter:NoConfig", "no configuration with token "+token)
}

func (s *Server) getProfile(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string `xml:"http://www.onvif.org/ver10/media/wsdl ProfileToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	return soap.El("trt:GetProfileResponse", s.profile("trt:Profile")), nil
}

func (s *Server) getVideoSourceConfiguration(c *call) (soap.Node, error) {
	var req struct {
		ConfigurationToken string `xml:"http://www.onvif.org/ver10/media/wsdl ConfigurationToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ConfigurationToken); t != VideoSourceConfig {
		return soap.Node{}, noConfig(t)
	}
	return soap.El("trt:GetVideoSourceConfigurationResponse", s.videoSourceConfiguration("trt:Configuration")), nil
}

func (s *Server) getVideoEncoderConfiguration(c *call) (soap.Node, error) {
	var req struct {
		ConfigurationToken string `xml:"http://www.onvif.org/ver10/media/wsdl ConfigurationToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ConfigurationToken); t != VideoEncoderToken {
		return soap.Node{}, noConfig(t)
	}
	return soap.El("trt:GetVideoEncoderConfigurationResponse", s.videoEncoderConfiguration("trt:Configuration")), nil
}

func mediaURI(uri string) soap.Node {
	return soap.El("trt:MediaUri",
		soap.Text("tt:Uri", uri),
		soap.Bool("tt:InvalidAfterConnect", false),
		soap.Bool("tt:InvalidAfterReboot", false),
		soap.Text("tt:Timeout", "PT0S"),
	)
}

// getStreamURI answers the RTSP URI of the go2rtc stream, without
// credentials: clients add their own (Frigate's Add camera dialog inserts
// the ONVIF username and password). The host is Options.RTSPHost, or the
// advertised host when that is empty.
func (s *Server) getStreamURI(c *call) (soap.Node, error) {
	var req struct {
		StreamSetup struct {
			Stream    string `xml:"http://www.onvif.org/ver10/schema Stream"`
			Transport struct {
				Protocol string `xml:"http://www.onvif.org/ver10/schema Protocol"`
			} `xml:"http://www.onvif.org/ver10/schema Transport"`
		} `xml:"http://www.onvif.org/ver10/media/wsdl StreamSetup"`
		ProfileToken string `xml:"http://www.onvif.org/ver10/media/wsdl ProfileToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	if st := strings.TrimSpace(req.StreamSetup.Stream); st != "" && st != "RTP-Unicast" {
		return soap.Node{}, soap.InvalidArgVal("ter:InvalidStreamSetup", "only RTP-Unicast streams are offered")
	}
	switch p := strings.TrimSpace(req.StreamSetup.Transport.Protocol); p {
	case "", "RTSP", "TCP", "UDP":
	default:
		return soap.Node{}, soap.InvalidArgVal("ter:InvalidStreamSetup", "transport "+p+" is not offered; use RTSP")
	}
	host := c.host
	if s.opts.RTSPHost != "" {
		host = s.opts.RTSPHost
	}
	uri := "rtsp://" + net.JoinHostPort(host, itoa(s.opts.RTSPPort)) + "/" + strings.TrimPrefix(s.opts.RTSPPath, "/")
	return soap.El("trt:GetStreamUriResponse", mediaURI(uri)), nil
}

func (s *Server) getSnapshotURI(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string `xml:"http://www.onvif.org/ver10/media/wsdl ProfileToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	if !s.snapshots() {
		return soap.Node{}, soap.ActionNotSupported("snapshots are not configured")
	}
	return soap.El("trt:GetSnapshotUriResponse", mediaURI(c.serviceURL(s.opts.SnapshotPath))), nil
}
