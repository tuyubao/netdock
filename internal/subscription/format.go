package subscription

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"netdock/internal/core"
)

// Render encodes a profile in the requested format. The profile is the only
// input: no encoder can read the database or widen the exposed material.
func Render(profile *Profile, format Format) ([]byte, error) {
	if profile == nil {
		return nil, fmt.Errorf("subscription: profile is required")
	}
	switch format {
	case FormatLinks:
		return renderLinks(profile)
	case FormatNetDock:
		return renderNetDockJSON(profile)
	case FormatSingBox:
		return renderSingBoxJSON(profile)
	case FormatClash:
		return renderClashYAML(profile)
	default:
		return nil, ErrInvalidFormat
	}
}

func renderLinks(profile *Profile) ([]byte, error) {
	var out strings.Builder
	for _, proxy := range profile.Proxies {
		link, err := shareLink(proxy)
		if err != nil {
			return nil, err
		}
		out.WriteString(link)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

func shareLink(proxy Proxy) (string, error) {
	var scheme string
	switch proxy.Protocol {
	case core.ProtocolTrojan:
		scheme = "trojan"
	case core.ProtocolVLESS:
		scheme = "vless"
	default:
		return "", fmt.Errorf("subscription: unsupported protocol %q", proxy.Protocol)
	}
	if proxy.Host == "" || proxy.Port == 0 || proxy.Secret == "" {
		return "", fmt.Errorf("subscription: incomplete proxy")
	}
	query := url.Values{}
	query.Set("security", "tls")
	query.Set("type", "tcp")
	if proxy.ServerName != "" {
		query.Set("sni", proxy.ServerName)
	}
	if len(proxy.ALPN) > 0 {
		query.Set("alpn", strings.Join(proxy.ALPN, ","))
	}
	if proxy.Protocol == core.ProtocolVLESS {
		query.Set("encryption", "none")
	}
	link := url.URL{
		Scheme:   scheme,
		User:     url.User(proxy.Secret),
		Host:     net.JoinHostPort(proxy.Host, strconv.Itoa(int(proxy.Port))),
		RawQuery: query.Encode(),
		Fragment: proxy.Name,
	}
	return link.String(), nil
}

type netDockDocument struct {
	Version     int            `json:"version"`
	GeneratedAt string         `json:"generated_at"`
	User        string         `json:"user"`
	Proxies     []netDockProxy `json:"proxies"`
	Warnings    []string       `json:"warnings,omitempty"`
}

type netDockProxy struct {
	Name       string     `json:"name"`
	Protocol   string     `json:"protocol"`
	Server     string     `json:"server"`
	ServerPort uint32     `json:"server_port"`
	TLS        netDockTLS `json:"tls"`
	Password   string     `json:"password,omitempty"`
	UUID       string     `json:"uuid,omitempty"`
}

type netDockTLS struct {
	Enabled    bool     `json:"enabled"`
	ServerName string   `json:"server_name,omitempty"`
	ALPN       []string `json:"alpn,omitempty"`
}

func renderNetDockJSON(profile *Profile) ([]byte, error) {
	document := netDockDocument{
		Version: 1, GeneratedAt: formatTime(profile.GeneratedAt),
		User: profile.DisplayName, Warnings: profile.Warnings,
		Proxies: make([]netDockProxy, 0, len(profile.Proxies)),
	}
	for _, proxy := range profile.Proxies {
		document.Proxies = append(document.Proxies, netDockProxy{
			Name: proxy.Name, Protocol: strings.ToLower(string(proxy.Protocol)),
			Server: proxy.Host, ServerPort: proxy.Port,
			TLS:      netDockTLS{Enabled: true, ServerName: proxy.ServerName, ALPN: proxy.ALPN},
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
		})
	}
	return json.MarshalIndent(document, "", "  ")
}

type singBoxDocument struct {
	Outbounds []singBoxOutbound `json:"outbounds"`
}

type singBoxOutbound struct {
	Type       string     `json:"type"`
	Tag        string     `json:"tag"`
	Server     string     `json:"server"`
	ServerPort uint32     `json:"server_port"`
	Password   string     `json:"password,omitempty"`
	UUID       string     `json:"uuid,omitempty"`
	TLS        singBoxTLS `json:"tls"`
}

type singBoxTLS struct {
	Enabled    bool     `json:"enabled"`
	ServerName string   `json:"server_name,omitempty"`
	ALPN       []string `json:"alpn,omitempty"`
}

func renderSingBoxJSON(profile *Profile) ([]byte, error) {
	document := singBoxDocument{Outbounds: make([]singBoxOutbound, 0, len(profile.Proxies))}
	for _, proxy := range profile.Proxies {
		document.Outbounds = append(document.Outbounds, singBoxOutbound{
			Type: strings.ToLower(string(proxy.Protocol)), Tag: proxy.Name,
			Server: proxy.Host, ServerPort: proxy.Port,
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
			TLS:      singBoxTLS{Enabled: true, ServerName: proxy.ServerName, ALPN: proxy.ALPN},
		})
	}
	return marshalJSON(document)
}

type clashDocument struct {
	Proxies []clashProxy `yaml:"proxies"`
}

type clashProxy struct {
	Name           string   `yaml:"name"`
	Type           string   `yaml:"type"`
	Server         string   `yaml:"server"`
	Port           uint32   `yaml:"port"`
	Password       string   `yaml:"password,omitempty"`
	UUID           string   `yaml:"uuid,omitempty"`
	SNI            string   `yaml:"sni,omitempty"`
	ALPN           []string `yaml:"alpn,omitempty"`
	SkipCertVerify bool     `yaml:"skip-cert-verify"`
	UDP            bool     `yaml:"udp"`
}

func renderClashYAML(profile *Profile) ([]byte, error) {
	document := clashDocument{Proxies: make([]clashProxy, 0, len(profile.Proxies))}
	for _, proxy := range profile.Proxies {
		document.Proxies = append(document.Proxies, clashProxy{
			Name: proxy.Name, Type: strings.ToLower(string(proxy.Protocol)),
			Server: proxy.Host, Port: proxy.Port,
			Password: secretFor(proxy.Protocol, proxy.Secret, true),
			UUID:     secretFor(proxy.Protocol, proxy.Secret, false),
			SNI:      proxy.ServerName, ALPN: proxy.ALPN,
			SkipCertVerify: false, UDP: true,
		})
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		return nil, fmt.Errorf("subscription: encode clash yaml: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("subscription: close clash yaml: %w", err)
	}
	return buffer.Bytes(), nil
}

// secretFor returns the password or UUID field appropriate to the protocol.
func secretFor(protocol core.Protocol, secret string, password bool) string {
	if protocol == core.ProtocolTrojan && password {
		return secret
	}
	if protocol == core.ProtocolVLESS && !password {
		return secret
	}
	return ""
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		value = time.Now()
	}
	return value.UTC().Format(time.RFC3339)
}

func marshalJSON(value any) ([]byte, error) {
	content, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("subscription: encode json: %w", err)
	}
	return content, nil
}
