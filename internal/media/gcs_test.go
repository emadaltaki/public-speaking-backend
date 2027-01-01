package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// The expected links were made with "gsutil signurl -r us-central1" and the
// throwaway key in testdata, so these tests check against Google's own signer.
func TestSignMatchesGsutil(t *testing.T) {
	g, err := NewGCS("my-bucket", fakeKey(t))
	if err != nil {
		t.Fatal(err)
	}
	g.Region = "us-central1"
	cases := []struct {
		want string
		make func() (string, error)
	}{
		{"https://storage.googleapis.com/my-bucket/coach/1/abc_x.mp4?x-goog-signature=a6e7b630ef5c13d2bd810a31cfd7e95155d6e1a50f1d37cc1c775ca554f902e19624619fb942f7eb56435dd1aba0e61d133fa6ef7934c3abb29d24ad1f4ecdbaf8539ebc675077dc4c5d9bcb0353e471f4d3a3dec1d8ebc8b2d5dc41d64cb3dd37945db8ba5546995ba763874cf7d096238f20e6a8c54780b87a344e06603531818de0ddfceb50c8428e24f8cf1be474d71f921873de15596acddafd3d4b944f7bf137d5b5f9b1c6987edb31b95207fdb832b401ee2d0d6d98864ff88c89b8bfb6e9a059afc23051215a698ff450bc3c4b13a42b32b8f907101b8b8415a5d154fefc7cb7a2c190dda34bd319b5f5ba3dbf0abc9e4b96761ab75a00b96dc4283f&x-goog-algorithm=GOOG4-RSA-SHA256&x-goog-credential=svc%40p.iam.gserviceaccount.com%2F20261230%2Fus-central1%2Fstorage%2Fgoog4_request&x-goog-date=20261230T205702Z&x-goog-expires=7200&x-goog-signedheaders=content-type%3Bhost", func() (string, error) { return g.UploadURL("coach/1/abc_x.mp4", "video/mp4", 2*time.Hour) }},
		{"https://storage.googleapis.com/my-bucket/coach/1/a%20b~c.mp4?x-goog-signature=90a7ec01d93e579acc1de623777eaca63580d24112e1a7a0804f353b68064411e8c0eace0023f4c41456d3df8adc72281ac0151a0b4139d4ca61950295fc341cc4af7a99e50994dd59e81832cc5f6c1ab270f897e979fdb14cb936d4b8569aa0896678251b912a465ae0917ce39151563809fb8eb9b799c71ff6d3a2a875dac1a6616ddc2c99170ce4cf00f3d6ed66b7d290661e998b58eee8d1c2e1a4c7f332fb0a2a5faacab0720f0a3b7edc98d52e8546227868e8c08c91a2182254ba91edaa6f9af0380625808e6f6df05d1180fb53e7ca92fc71e93b2d0157bacc49898dae91078380dca6b2287b37e1ecc757360d82ba4e38446d66547ea477ccc77821&x-goog-algorithm=GOOG4-RSA-SHA256&x-goog-credential=svc%40p.iam.gserviceaccount.com%2F20261230%2Fus-central1%2Fstorage%2Fgoog4_request&x-goog-date=20261230T205703Z&x-goog-expires=1800&x-goog-signedheaders=host", func() (string, error) { return g.ReadURL("coach/1/a b~c.mp4", 30*time.Minute) }},
	}
	for _, c := range cases {
		want, _ := url.Parse(c.want)
		at, _ := time.Parse("20060102T150405Z", want.Query().Get("x-goog-date"))
		g.Now = func() time.Time { return at }
		got, err := c.make()
		if err != nil {
			t.Fatal(err)
		}
		gu, _ := url.Parse(got)
		if gu.Path != want.Path {
			t.Errorf("path %q, want %q", gu.Path, want.Path)
		}
		for k, v := range want.Query() {
			if gu.Query().Get(k) != v[0] {
				t.Errorf("%s = %q, want %q", k, gu.Query().Get(k), v[0])
			}
		}
	}
}

func TestDelete(t *testing.T) {
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	g, err := NewGCS("b", fakeKey(t))
	if err != nil {
		t.Fatal(err)
	}
	g.Scheme, g.Host = "http", strings.TrimPrefix(srv.URL, "http://")
	if err := g.Delete(context.Background(), "coach/1/x.mp4"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodDelete || path != "/b/coach/1/x.mp4" {
		t.Fatalf("got %s %s", method, path)
	}
}

// fakeKey builds a service account key from the throwaway key in testdata
// (kept base64-encoded so secret scanners don't mistake it for a real one).
func fakeKey(t *testing.T) []byte {
	t.Helper()
	b64, err := os.ReadFile("testdata/fake-key.b64")
	if err != nil {
		t.Fatal(err)
	}
	pem, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b64)))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]string{"client_email": "svc@p.iam.gserviceaccount.com", "private_key": string(pem)})
	return out
}
