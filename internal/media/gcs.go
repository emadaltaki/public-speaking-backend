// Package media keeps coach-session videos and voice recordings in a private
// Google Cloud Storage bucket. Browsers upload and play files through
// short-lived signed links, so files never pass through the API (Vercel
// refuses request bodies over 4.5 MB) and the bucket is never public.
package media

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Storage hands out signed links for one bucket.
type Storage interface {
	// UploadURL is a link the browser PUTs the file to, sending exactly this
	// Content-Type header.
	UploadURL(object, contentType string, ttl time.Duration) (string, error)
	// ReadURL is a link to play or download the file.
	ReadURL(object string, ttl time.Duration) (string, error)
	Delete(ctx context.Context, object string) error
}

// GCS signs links with a service account key (V4 signing).
type GCS struct {
	Bucket      string
	ClientEmail string
	Key         *rsa.PrivateKey
	Region      string       // defaults to auto
	Host        string       // defaults to storage.googleapis.com; tests point it elsewhere
	Scheme      string       // defaults to https
	Client      *http.Client // for Delete
	Now         func() time.Time
}

// NewGCS reads a service account JSON key, as downloaded from Google Cloud.
func NewGCS(bucket string, keyJSON []byte) (*GCS, error) {
	var k struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
	}
	if err := json.Unmarshal(keyJSON, &k); err != nil {
		return nil, fmt.Errorf("service account key: %w", err)
	}
	if bucket == "" || k.ClientEmail == "" || k.PrivateKey == "" {
		return nil, errors.New("service account key: missing bucket, client_email or private_key")
	}
	block, _ := pem.Decode([]byte(k.PrivateKey))
	if block == nil {
		return nil, errors.New("service account key: private_key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		parsed, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("service account key: %w", err)
		}
	}
	rk, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("service account key: not an RSA key")
	}
	return &GCS{Bucket: bucket, ClientEmail: k.ClientEmail, Key: rk}, nil
}

func (g *GCS) UploadURL(object, contentType string, ttl time.Duration) (string, error) {
	return g.sign(http.MethodPut, object, map[string]string{"content-type": contentType}, ttl)
}

func (g *GCS) ReadURL(object string, ttl time.Duration) (string, error) {
	return g.sign(http.MethodGet, object, nil, ttl)
}

func (g *GCS) Delete(ctx context.Context, object string) error {
	u, err := g.sign(http.MethodDelete, object, nil, 5*time.Minute)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	client := g.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("delete %s: %w", object, err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete %s: status %d", object, resp.StatusCode)
	}
	return nil
}

// sign builds a V4 signed URL:
// https://cloud.google.com/storage/docs/access-control/signing-urls-manually
func (g *GCS) sign(method, object string, headers map[string]string, ttl time.Duration) (string, error) {
	host, scheme := g.Host, g.Scheme
	if host == "" {
		host = "storage.googleapis.com"
	}
	if scheme == "" {
		scheme = "https"
	}
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	t := now().UTC()
	stamp := t.Format("20060102T150405Z")
	region := g.Region
	if region == "" {
		region = "auto"
	}
	scope := t.Format("20060102") + "/" + region + "/storage/goog4_request"
	if ttl <= 0 || ttl > 7*24*time.Hour {
		return "", errors.New("signed link lifetime must be between 1s and 7 days")
	}

	hdrs := map[string]string{"host": host}
	for k, v := range headers {
		hdrs[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	names := make([]string, 0, len(hdrs))
	for k := range hdrs {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + hdrs[k] + "\n")
	}
	signedHeaders := strings.Join(names, ";")

	q := map[string]string{
		"x-goog-algorithm":     "GOOG4-RSA-SHA256",
		"x-goog-credential":    g.ClientEmail + "/" + scope,
		"x-goog-date":          stamp,
		"x-goog-expires":       fmt.Sprint(int(ttl.Seconds())),
		"x-goog-signedheaders": signedHeaders,
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = encode(k) + "=" + encode(q[k])
	}
	query := strings.Join(parts, "&")

	path := "/" + g.Bucket + "/" + encodePath(object)
	canonical := strings.Join([]string{method, path, query, canonHeaders.String(), signedHeaders, "UNSIGNED-PAYLOAD"}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	toSign := "GOOG4-RSA-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	digest := sha256.Sum256([]byte(toSign))
	sig, err := rsa.SignPKCS1v15(rand.Reader, g.Key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return scheme + "://" + host + path + "?" + query + "&x-goog-signature=" + hex.EncodeToString(sig), nil
}

// encode percent-encodes everything but RFC 3986 unreserved characters.
func encode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func encodePath(object string) string {
	segs := strings.Split(object, "/")
	for i, s := range segs {
		segs[i] = encode(s)
	}
	return strings.Join(segs, "/")
}
