package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	httpV1proto "github.com/roadrunner-server/api/v4/build/http/v1"
	"github.com/roadrunner-server/pool/payload"
	poolImp "github.com/roadrunner-server/pool/pool/static_pool"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	urlEncoded = "application/x-www-form-urlencoded"
	binaryType = "application/octet-stream"
)

type testLogger struct{}

func (testLogger) NamedLogger(string) *zap.Logger { return zap.NewNop() }

type capturePool struct {
	Pool
	t            *testing.T
	request      *httpV1proto.Request
	body         string
	checkUploads func([]byte)
}

func (p *capturePool) Exec(_ context.Context, pl *payload.Payload, _ chan struct{}) (chan *poolImp.PExec, error) {
	p.request = new(httpV1proto.Request)
	if err := proto.Unmarshal(pl.Context, p.request); err != nil {
		p.t.Fatal(err)
	}
	p.body = string(pl.Body)
	if p.checkUploads != nil {
		p.checkUploads(p.request.Uploads)
	}
	return nil, errors.New("worker failed")
}

func newTestPlugin(t *testing.T, pool Pool) *Plugin {
	t.Helper()
	p := &Plugin{}
	if err := p.Init(nil, testLogger{}); err != nil {
		t.Fatal(err)
	}
	p.wrkPool = pool
	return p
}

func TestHandlerBody(t *testing.T) {
	tests := []struct {
		name, method, contentType, body string
		base64, parsed                  bool
		want                            string
	}{
		{"nested fields", http.MethodPost, urlEncoded + "; charset=UTF-8", "user[name]=A+B&tag[]=a&tag[]=b&key=1&key=2&empty=", false, true,
			`{"empty":"","key":"2","tag":["a","b"],"user":{"name":"A B"}}`},
		{"encoded form", http.MethodPut, urlEncoded, "value=%26%2B%3D", true, true, `{"value":"\u0026+="}`},
		{"empty parent", http.MethodPatch, urlEncoded, "a=&a[b]=1", false, true, `{"a":{"b":"1"}}`},
		{"too deep", http.MethodPost, urlEncoded, "key" + strings.Repeat("[a]", 127) + "=1&valid=2", false, true, `{"valid":"2"}`},
		{"invalid UTF-8", http.MethodPost, urlEncoded, "key=%FF", false, true, "{\"key\":\"\uFFFD\"}"},
		{"empty form", http.MethodPost, urlEncoded, "", false, true, ""},
		{"JSON", http.MethodPost, "application/json", `{"key":1}`, false, false, `{"key":1}`},
		{"unrelated MIME parameters", http.MethodPost, "text/plain; charset=", "hello world", false, false, "hello world"},
		{"binary", http.MethodPost, binaryType, "\x00\xff", true, false, "\x00\xff"},
		{"no content type", http.MethodPost, "", "a=b", false, false, "a=b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := &capturePool{t: t}
			event := events.APIGatewayV2HTTPRequest{
				Headers:         map[string]string{"content-type": tt.contentType},
				RawQueryString:  "key=query&other=1",
				Body:            tt.body,
				IsBase64Encoded: tt.base64,
			}
			event.RequestContext.HTTP.Method = tt.method
			if tt.base64 {
				event.Body = base64.StdEncoding.EncodeToString([]byte(tt.body))
			}
			res, err := newTestPlugin(t, pool).handler()(t.Context(), event)
			if err != nil || pool.request == nil {
				t.Fatalf("request did not reach the worker: %+v, %v", res, err)
			}
			if pool.request.Parsed != tt.parsed || pool.body != tt.want {
				t.Errorf("parsed=%t body=%q, want parsed=%t body=%q", pool.request.Parsed, pool.body, tt.parsed, tt.want)
			}
			if pool.request.RawQuery != event.RawQueryString || len(pool.request.Uploads) != 0 {
				t.Errorf("unexpected query or uploads: %v", pool.request)
			}
		})
	}
}

func TestHandlerMultipart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.SetBoundary("FormBoundaryAaB03x"); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("user[name]", "Ada"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.bin", "b.bin"} {
		part, err := w.CreateFormFile("user[files][]", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(name + "\x00\xff")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	event := events.APIGatewayV2HTTPRequest{
		Headers:         map[string]string{"Content-Type": w.FormDataContentType()},
		Body:            base64.StdEncoding.EncodeToString(body.Bytes()),
		IsBase64Encoded: true,
	}
	event.RequestContext.HTTP.Method = http.MethodPost
	pool := &capturePool{t: t}
	pool.checkUploads = func(raw []byte) {
		var uploads map[string]map[string][]fileUpload
		if err := json.Unmarshal(raw, &uploads); err != nil {
			t.Fatalf("invalid upload metadata %q: %v", raw, err)
		}
		files := uploads["user"]["files"]
		if len(files) != 2 {
			t.Fatalf("expected two uploads, got %s", raw)
		}
		for i, name := range []string{"a.bin", "b.bin"} {
			file := files[i]
			want := name + "\x00\xff"
			if file.Name != name || file.Mime != binaryType || file.Size != int64(len(want)) || file.Error != 0 {
				t.Errorf("unexpected upload metadata: %+v", file)
			}
			data, err := os.ReadFile(file.TmpName)
			if err != nil || string(data) != want {
				t.Errorf("worker read %q, %v; want %q", data, err, want)
			}
		}
	}
	handle := newTestPlugin(t, pool).handler()
	res, err := handle(t.Context(), event)
	if err != nil || res.StatusCode != 500 || pool.request == nil {
		t.Fatalf("expected worker failure, got %+v, %v", res, err)
	}
	if !pool.request.Parsed || pool.body != `{"user":{"name":"Ada"}}` {
		t.Errorf("parsed=%t body=%q", pool.request.Parsed, pool.body)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("temporary files after worker failure: %v, %v", files, err)
	}

	pool.checkUploads = nil
	event.Headers["Content-Type"] = "application/json"
	event.Body = `{"id":1}`
	event.IsBase64Encoded = false
	if _, err := handle(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if pool.request.Parsed || len(pool.request.Uploads) != 0 || pool.body != event.Body {
		t.Errorf("form state leaked into the next request: %v, %q", pool.request, pool.body)
	}
}

func TestFileOnlyFormWithMissingTempDir(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	event := events.APIGatewayV2HTTPRequest{
		Headers: map[string]string{"content-type": `Multipart/Form-Data; boundary="X"`},
		Body:    "--X\r\nContent-Disposition: form-data; name=\"photo\"; filename=\"photo.jpg\"\r\nContent-Type: image/jpeg\r\n\r\nimage\r\n--X--\r\n",
	}
	event.RequestContext.HTTP.Method = http.MethodPost
	pool := &capturePool{t: t}
	res, err := newTestPlugin(t, pool).handler()(t.Context(), event)
	if err != nil || pool.request == nil {
		t.Fatalf("request did not reach the worker: %+v, %v", res, err)
	}
	const want = `{"photo":{"name":"photo.jpg","mime":"image/jpeg","size":0,"error":6,"tmpName":""}}`
	if !pool.request.Parsed || pool.body != "" || string(pool.request.Uploads) != want {
		t.Errorf("parsed=%t body=%q uploads=%s", pool.request.Parsed, pool.body, pool.request.Uploads)
	}
}

func TestInvalidBodySkipsWorker(t *testing.T) {
	const filePart = "--X\r\nContent-Disposition: form-data; name=\"a\"; filename=\"a.txt\"\r\n\r\ntext\r\n"
	tests := []struct {
		name, contentType, body string
		base64                  bool
	}{
		{"bad base64", binaryType, "%%%", true},
		{"invalid escape", urlEncoded, "ok=a&bad=%zz", false},
		{"conflicting keys", urlEncoded, "a=1&a[b]=2", false},
		{"missing boundary", "multipart/form-data", "data", false},
		{"truncated part", "multipart/form-data; boundary=X", "--X\r\nContent-Disposition: form-data; name=\"f\"\r\n\r\nvalue", false},
		{"conflicting uploads", "multipart/form-data; boundary=X", filePart + strings.Replace(filePart, `"a"`, `"a[b]"`, 1) + "--X--\r\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			pool := &capturePool{t: t}
			event := events.APIGatewayV2HTTPRequest{
				Headers:         map[string]string{"Content-Type": tt.contentType},
				Body:            tt.body,
				IsBase64Encoded: tt.base64,
			}
			event.RequestContext.HTTP.Method = http.MethodPost
			res, err := newTestPlugin(t, pool).handler()(t.Context(), event)
			if err != nil || res.StatusCode != 400 || pool.request != nil {
				t.Fatalf("expected 400 before dispatch, got %+v, %v; worker request %v", res, err, pool.request)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("temporary files after parse failure: %v, %v", files, err)
			}
		})
	}
}
