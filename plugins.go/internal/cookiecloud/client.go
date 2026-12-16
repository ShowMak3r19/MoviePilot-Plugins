package cookiecloud

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CookieEntry matches CookieCloud browser cookie JSON format.
type CookieEntry struct {
	Domain         string  `json:"domain"`
	Name           string  `json:"name"`
	Value          string  `json:"value"`
	Path           string  `json:"path,omitempty"`
	Secure         bool    `json:"secure,omitempty"`
	HttpOnly       bool    `json:"httpOnly,omitempty"`
	ExpirationDate float64 `json:"expirationDate,omitempty"`
}

// Payload represents decrypted CookieCloud root object.
type Payload struct {
	CookieData       map[string][]CookieEntry `json:"cookie_data"`
	LocalStorageData map[string]any           `json:"local_storage_data,omitempty"`
	UpdateTime       string                   `json:"update_time,omitempty"`
}

// Client fetches and updates cookies against local or remote CookieCloud server.
type Client struct {
	BaseURL  string
	UUID     string
	Password string
	HTTP     *http.Client
}

// NewClient constructs a CookieCloud client. Defaults BaseURL to local MP CookieCloud.
func NewClient(baseURL, uuid, password string) *Client {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		u = "http://127.0.0.1:13000/cookiecloud"
	}
	return &Client{
		BaseURL:  u,
		UUID:     strings.TrimSpace(uuid),
		Password: strings.TrimSpace(password),
		HTTP:     &http.Client{Timeout: 20 * time.Second},
	}
}

// DeriveKey computes the 16-char CookieCloud passphrase: md5(uuid + "-" + password)[:16].
func DeriveKey(uuid, password string) string {
	sum := md5.Sum([]byte(strings.TrimSpace(uuid) + "-" + strings.TrimSpace(password)))
	return hex.EncodeToString(sum[:])[:16]
}

// Fetch retrieves and decrypts the full CookieCloud payload.
func (c *Client) Fetch(ctx context.Context) (*Payload, error) {
	if c.UUID == "" || c.Password == "" {
		return nil, errors.New("CookieCloud UUID 或 Password 未配置")
	}
	endpoint := fmt.Sprintf("%s/get/%s", c.BaseURL, url.PathEscape(c.UUID))
	bodyBytes, _ := json.Marshal(map[string]string{"password": c.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 CookieCloud 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("CookieCloud 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("解析 CookieCloud 响应失败: %w", err)
	}
	if _, hasPlain := root["cookie_data"]; hasPlain {
		var p Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.CookieData == nil {
			p.CookieData = map[string][]CookieEntry{}
		}
		return &p, nil
	}
	if encRaw, ok := root["encrypted"]; ok {
		var encStr string
		if err := json.Unmarshal(encRaw, &encStr); err != nil {
			return nil, err
		}
		plain, err := DecryptCryptoJSAESCBC(encStr, DeriveKey(c.UUID, c.Password))
		if err != nil {
			return nil, err
		}
		var p Payload
		if err := json.Unmarshal(plain, &p); err != nil {
			return nil, err
		}
		if p.CookieData == nil {
			p.CookieData = map[string][]CookieEntry{}
		}
		return &p, nil
	}
	return nil, errors.New("CookieCloud 响应缺少 cookie_data 或 encrypted")
}

// GetDomainCookieString builds a "k1=v1; k2=v2" cookie header for the given domain or URL.
func (c *Client) GetDomainCookieString(ctx context.Context, target string) (string, error) {
	payload, err := c.Fetch(ctx)
	if err != nil {
		return "", err
	}
	return ExtractDomainCookieString(payload, target), nil
}

// ExtractDomainCookieString matches cookies belonging to a host/domain from a fetched payload.
func ExtractDomainCookieString(payload *Payload, target string) string {
	if payload == nil || len(payload.CookieData) == 0 {
		return ""
	}
	host := normalizeHost(target)
	if host == "" {
		return ""
	}
	kv := make(map[string]string)
	var order []string
	for domainKey, list := range payload.CookieData {
		dk := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domainKey)), ".")
		for _, ck := range list {
			cd := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ck.Domain)), ".")
			if cd == "" {
				cd = dk
			}
			if domainMatches(host, cd) || domainMatches(host, dk) {
				name := strings.TrimSpace(ck.Name)
				if name == "" {
					continue
				}
				if _, exists := kv[name]; !exists {
					order = append(order, name)
				}
				kv[name] = ck.Value
			}
		}
	}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		parts = append(parts, fmt.Sprintf("%s=%s", k, kv[k]))
	}
	return strings.Join(parts, "; ")
}

// UpdateDomainCookies merges updated cookies for a domain and uploads encrypted payload to CookieCloud.
func (c *Client) UpdateDomainCookies(ctx context.Context, domain string, entries []CookieEntry) error {
	if c.UUID == "" || c.Password == "" {
		return errors.New("CookieCloud UUID 或 Password 未配置")
	}
	payload, err := c.Fetch(ctx)
	if err != nil {
		payload = &Payload{
			CookieData:       map[string][]CookieEntry{},
			LocalStorageData: map[string]any{},
		}
	}
	if payload.CookieData == nil {
		payload.CookieData = map[string][]CookieEntry{}
	}
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(normalizeHost(domain))), ".")
	if norm == "" {
		return errors.New("域名不能为空")
	}
	payload.CookieData[norm] = entries
	payload.UpdateTime = time.Now().UTC().Format(time.RFC3339)
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	enc, err := EncryptCryptoJSAESCBC(plain, DeriveKey(c.UUID, c.Password))
	if err != nil {
		return err
	}
	reqBody, _ := json.Marshal(map[string]string{
		"uuid":      c.UUID,
		"encrypted": enc,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/update", bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("上传 CookieCloud 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("上传 CookieCloud 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// ParseCookieHeader parses "a=1; b=2" into CookieEntry slices for a domain.
func ParseCookieHeader(domain, cookieHeader string) []CookieEntry {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(normalizeHost(domain))), ".")
	var out []CookieEntry
	for _, seg := range strings.Split(cookieHeader, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" || !strings.Contains(seg, "=") {
			continue
		}
		k, v, _ := strings.Cut(seg, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out = append(out, CookieEntry{
			Domain: "." + d,
			Name:   k,
			Value:  strings.TrimSpace(v),
			Path:   "/",
		})
	}
	return out
}

func normalizeHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	s = strings.TrimPrefix(strings.ToLower(s), ".")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func domainMatches(host, cookieDomain string) bool {
	if host == "" || cookieDomain == "" {
		return false
	}
	if host == cookieDomain {
		return true
	}
	if strings.HasSuffix(host, "."+cookieDomain) {
		return true
	}
	if strings.HasSuffix(cookieDomain, "."+host) {
		return true
	}
	return false
}

// evpBytesToKey derives 32-byte AES-256 key and 16-byte IV matching OpenSSL / CryptoJS.
func evpBytesToKey(passphrase, salt []byte) (key, iv []byte) {
	var derived []byte
	var prev []byte
	for len(derived) < 48 {
		h := md5.New()
		h.Write(prev)
		h.Write(passphrase)
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	return derived[:32], derived[32:48]
}

// DecryptCryptoJSAESCBC decrypts OpenSSL Salted__ AES-256-CBC base64 string.
func DecryptCryptoJSAESCBC(b64, passphrase string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("Base64 解码失败: %w", err)
	}
	if len(raw) < 16 || string(raw[:8]) != "Salted__" {
		return nil, errors.New("无效的 CryptoJS Salted__ 密文头")
	}
	salt := raw[8:16]
	ct := raw[16:]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("密文长度不是 AES 分组整数倍")
	}
	key, iv := evpBytesToKey([]byte(passphrase), salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
	pad := int(plain[len(plain)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("PKCS7 填充无效（密码可能不正确）")
	}
	for i := len(plain) - pad; i < len(plain); i++ {
		if int(plain[i]) != pad {
			return nil, errors.New("PKCS7 填充校验失败")
		}
	}
	return plain[:len(plain)-pad], nil
}

// EncryptCryptoJSAESCBC encrypts plaintext to OpenSSL Salted__ AES-256-CBC base64 string.
func EncryptCryptoJSAESCBC(plain []byte, passphrase string) (string, error) {
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, iv := evpBytesToKey([]byte(passphrase), salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padLen := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := make([]byte, len(plain)+padLen)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	out := make([]byte, 0, 16+len(ct))
	out = append(out, []byte("Salted__")...)
	out = append(out, salt...)
	out = append(out, ct...)
	return base64.StdEncoding.EncodeToString(out), nil
}
