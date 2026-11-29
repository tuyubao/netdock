package subscription

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/url"
	"strings"
)

type landingCard struct {
	Name string
	URL  string
}

type landingData struct {
	Title       string
	Description string
	Cards       []landingCard
	Nonce       string
}

var landingTemplate = template.Must(template.New("subscription-landing").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style nonce="{{.Nonce}}">:root{font-family:Inter,system-ui,sans-serif;color:#202124;background:#f5f6f8}*{box-sizing:border-box}body{margin:0;padding:40px 18px}.shell{max-width:760px;margin:auto}.head{margin-bottom:24px}.head h1{font-size:28px;margin:0 0 8px}.head p{color:#68707d;margin:0;white-space:pre-wrap}.grid{display:grid;gap:12px}.card{background:#fff;border:1px solid #dfe3e8;border-radius:10px;padding:18px}.card h2{font-size:16px;margin:0 0 12px}.row{display:flex;gap:8px}.row input{min-width:0;flex:1;height:38px;border:1px solid #c9cdd2;border-radius:6px;padding:0 10px;color:#525966;background:#fafafa}.row button{height:38px;border:0;border-radius:6px;padding:0 16px;background:#1f6feb;color:#fff;font-weight:600;cursor:pointer}.status{min-height:20px;margin:8px 0 0;color:#39704f;font-size:12px}.copy-fallback{color:#68707d;font-size:12px;margin-top:18px}@media(max-width:560px){body{padding:24px 12px}.row{display:block}.row input,.row button{width:100%}.row button{margin-top:8px}}</style></head>
<body><main class="shell"><header class="head"><h1>{{.Title}}</h1>{{if .Description}}<p>{{.Description}}</p>{{end}}</header><section class="grid">{{range .Cards}}<article class="card"><h2>{{.Name}}</h2><div class="row"><input readonly value="{{.URL}}" aria-label="{{.Name}} subscription URL"><button type="button" data-url="{{.URL}}">复制地址</button></div><p class="status" aria-live="polite"></p></article>{{end}}</section><p class="copy-fallback">如果自动复制失败，请选择输入框中的地址手动复制。刷新客户端订阅即可获取服务端最新规则。</p></main>
<script nonce="{{.Nonce}}">document.addEventListener('click',async function(e){const b=e.target.closest('button[data-url]');if(!b)return;const s=b.closest('.card').querySelector('.status');try{await navigator.clipboard.writeText(b.dataset.url);s.textContent='已复制';}catch(_){const i=b.closest('.card').querySelector('input');i.focus();i.select();s.textContent='请手动复制已选中的地址';}});</script></body></html>`))

func (s *Service) Landing(ctx context.Context, plaintext, publicBaseURL string) (*LandingPage, error) {
	token, err := s.tokens.Resolve(ctx, plaintext)
	if err != nil {
		return nil, ErrTokenNotFound
	}
	if _, err := s.buildProfile(ctx, token.UserID); err != nil {
		if err == ErrUserInactive {
			return nil, ErrTokenNotFound
		}
		return nil, err
	}
	cfg, err := s.configs.Get(ctx)
	if err != nil {
		return nil, err
	}
	base := s.baseURL
	if strings.TrimSpace(publicBaseURL) != "" {
		parsed, parseErr := url.Parse(publicBaseURL)
		if parseErr != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("subscription: landing base URL must be an HTTPS origin")
		}
		base = parsed
	}
	if base == nil {
		return nil, fmt.Errorf("subscription: public_base_url is required for landing page subscriptions")
	}
	cards := make([]landingCard, 0, len(cfg.ClientCards))
	for _, card := range cfg.ClientCards {
		if !card.Enabled {
			continue
		}
		cards = append(cards, landingCard{Name: clientDisplayName(card.Client), URL: s.formatURL(plaintext, card.Client, base)})
	}
	nonceBytes := make([]byte, 18)
	if _, err := rand.Read(nonceBytes); err != nil {
		return nil, fmt.Errorf("subscription: generate landing nonce: %w", err)
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	var content bytes.Buffer
	if err := landingTemplate.Execute(&content, landingData{Title: cfg.Title, Description: cfg.Description, Cards: cards, Nonce: nonce}); err != nil {
		return nil, fmt.Errorf("subscription: render landing page: %w", err)
	}
	s.tokens.MarkUsed(ctx, token.ID, "landing", "")
	return &LandingPage{Content: content.Bytes(), Revision: cfg.Revision, Nonce: nonce}, nil
}

func (s *Service) formatURL(plaintext, format string, base *url.URL) string {
	path := "/api/v1/subscriptions/public/" + url.PathEscape(plaintext)
	if base == nil {
		return path + "?format=" + url.QueryEscape(format)
	}
	copied := *base
	copied.Path = strings.TrimSuffix(copied.Path, "/") + path
	copied.RawQuery = "format=" + url.QueryEscape(format)
	return copied.String()
}

func clientDisplayName(client string) string {
	switch client {
	case "clash":
		return "Clash / Mihomo"
	case "surge":
		return "Surge"
	case "v2ray":
		return "v2rayN / v2rayNG / V2rayU"
	case "links":
		return "通用分享链接"
	case "singbox":
		return "sing-box"
	case "netdock":
		return "NetDock JSON"
	default:
		return client
	}
}
