// SPDX-FileCopyrightText: 2018 Stefan Majewsky <majewsky@gmx.net>
// SPDX-License-Identifier: Apache-2.0

package schwift

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type tempurlBogusBackend struct {
	mockInfoText string
}

func (tempurlBogusBackend) EndpointURL() string {
	return "https://example.com/v1/AUTH_example/"
}
func (tempurlBogusBackend) Clone(newEndpointURL string) Backend {
	panic("unimplemented")
}
func (tBB tempurlBogusBackend) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/info" {
		reader := strings.NewReader(tBB.mockInfoText)
		return &http.Response{Body: io.NopCloser(reader)}, nil
	}
	panic("unimplemented")
}

func expectString(t *testing.T, expected, actual string) {
	if actual != expected {
		t.Error("temp URL generation failed")
		t.Logf("expected: %s\n", expected)
		t.Logf("actual: %s\n", actual)
	}
}

func must(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err.Error())
	}
}

func TestObjectTempURLSha1Only(t *testing.T) {
	// setup a bogus backend, account, container and object with exact names to
	// reproducibly generate a temp URL
	account, err := InitializeAccount(tempurlBogusBackend{
		mockInfoText: `{ "tempurl": { "allowed_digests": [ "sha1" ]}}`,
	})
	must(t, err)

	actualURL, err := account.Container("foo").Object("bar").TempURL(t.Context(), "supersecretkey", http.MethodGet, time.Unix(1e9, 0))
	must(t, err)

	expectedURL := "https://example.com/v1/AUTH_example/foo/bar?temp_url_sig=ed44d92005345aee463c884d76d4850ef6d2778d&temp_url_expires=1000000000"
	expectString(t, expectedURL, actualURL)
}

func TestObjectTempURL(t *testing.T) {
	// setup a bogus backend, account, container and object with exact names to
	// reproducibly generate a temp URL
	account, err := InitializeAccount(tempurlBogusBackend{
		mockInfoText: `{ "tempurl": { "allowed_digests": [ "sha1", "sha256", "sha512"]}}`,
	})
	must(t, err)

	actualURL, err := account.Container("foo").Object("bar").TempURL(t.Context(), "supersecretkey", http.MethodGet, time.Unix(1e9, 0))
	must(t, err)

	expectedURL := "https://example.com/v1/AUTH_example/foo/bar?temp_url_sig=5fc94a988b502d83e88863774812636ef0133b8aae04b20366fd906bff41189f&temp_url_expires=1000000000"
	expectString(t, expectedURL, actualURL)
}

type copyBackend struct {
	tempurlBogusBackend
	requests []*http.Request
	manifest string
	failCopy bool
}

func (b *copyBackend) Do(req *http.Request) (*http.Response, error) {
	b.requests = append(b.requests, req)
	resp := &http.Response{StatusCode: http.StatusCreated, Header: make(http.Header), Body: http.NoBody}
	switch req.Method {
	case http.MethodHead:
		resp.StatusCode = http.StatusOK
		resp.Header.Set("X-Static-Large-Object", "True")
		resp.Header.Set("X-Object-Meta-Color", "red")
	case http.MethodGet:
		resp.StatusCode = http.StatusOK
		if req.URL.Query().Get("marker") != "" {
			resp.Body = io.NopCloser(strings.NewReader("[]"))
		} else {
			resp.Body = io.NopCloser(strings.NewReader(b.manifest))
		}
	case "COPY":
		if b.failCopy {
			resp.StatusCode = http.StatusForbidden
		}
	}
	return resp, nil
}

func TestCopyReuseSegments(t *testing.T) {
	b := &copyBackend{}
	account, err := InitializeAccount(b)
	must(t, err)
	c := account.Container("files")
	src, dst := c.Object("src"), c.Object("dst")
	opts := &CopyOptions{ReuseSegments: true, DuplicateSegmentsTo: &SegmentingOptions{SegmentContainer: c}}
	if src.CopyTo(t.Context(), dst, opts, nil) == nil || len(b.requests) != 0 {
		t.Fatal("expected incompatible options to fail before making requests")
	}
	opts.DuplicateSegmentsTo = nil
	must(t, src.CopyTo(t.Context(), dst, opts, nil))
	if len(b.requests) != 1 || b.requests[0].Method != "COPY" || b.requests[0].URL.Query().Get("multipart-manifest") != "get" ||
		b.requests[0].Header.Get("Destination") != "files/dst" {
		t.Fatal("expected a single manifest COPY")
	}
}

func TestCopyDuplicateSegments(t *testing.T) {
	b := &copyBackend{manifest: `[{"path":"/parts/one","range":"2-"},{"data":"YQ=="},{"path":"/parts/two"}]`}
	account, err := InitializeAccount(b)
	must(t, err)
	c := account.Container("files")
	src, dst := c.Object("src"), c.Object("dst")
	opts := &CopyOptions{DuplicateSegmentsTo: &SegmentingOptions{SegmentContainer: c, SegmentPrefix: "new/"}}
	must(t, src.CopyTo(t.Context(), dst, opts, nil))
	if len(b.requests) != 5 {
		t.Fatalf("expected HEAD, GET, two COPYs and PUT, got %d requests", len(b.requests))
	}
	if b.requests[1].URL.Query().Get("format") != "raw" {
		t.Fatal("expected raw manifest")
	}
	for i, name := range []string{"one", "two"} {
		r := b.requests[i+2]
		if r.Method != "COPY" || !strings.HasSuffix(r.URL.Path, "/parts/"+name) ||
			r.Header.Get("Destination") != fmt.Sprintf("files/new/%016d", i+1) {
			t.Fatalf("unexpected segment request: %v", r)
		}
	}
	put := b.requests[4]
	if put.Method != http.MethodPut || put.URL.Query().Get("multipart-manifest") != "put" || put.Header.Get("X-Object-Meta-Color") != "red" {
		t.Fatal("expected a manifest PUT with source metadata")
	}
	var segments []sloSegmentInfo
	must(t, json.NewDecoder(put.Body).Decode(&segments))
	if len(segments) != 3 || segments[0].Range != "2-" || segments[1].DataBase64 != "YQ==" || segments[2].Range != "" ||
		segments[0].Path != "/files/new/0000000000000001" || segments[2].Path != "/files/new/0000000000000002" {
		t.Fatalf("unexpected manifest: %+v", segments)
	}
}

func TestCopySegmentFailure(t *testing.T) {
	b := &copyBackend{manifest: `[{"path":"/parts/one"}]`, failCopy: true}
	account, err := InitializeAccount(b)
	must(t, err)
	c := account.Container("files")
	opts := &CopyOptions{DuplicateSegmentsTo: &SegmentingOptions{SegmentContainer: c}}
	err = c.Object("src").CopyTo(t.Context(), c.Object("dst"), opts, nil)
	if !Is(err, http.StatusForbidden) || len(b.requests) != 3 || b.requests[2].Method != "COPY" {
		t.Fatalf("expected to stop at the failed COPY, got %v (%d requests)", err, len(b.requests))
	}
}

func TestCopyDynamicSegments(t *testing.T) {
	b := &copyBackend{manifest: `[{"name":"old/1","bytes":42,"last_modified":"2024-01-01T01:00:00"}]`}
	account, err := InitializeAccount(b)
	must(t, err)
	c := account.Container("files")
	src, dst := c.Object("src"), c.Object("dst")
	headers := NewObjectHeaders()
	headers.Set("X-Object-Manifest", "files/old/")
	src.headers = &headers
	opts := &CopyOptions{DuplicateSegmentsTo: &SegmentingOptions{SegmentContainer: c, SegmentPrefix: "old/sub/", Strategy: DynamicLargeObject}}
	err = src.CopyTo(t.Context(), dst, opts, nil)
	if !errors.Is(err, ErrSegmentInvalid) || len(b.requests) != 2 {
		t.Fatalf("expected to reject overlapping prefixes after listing, got %v", err)
	}
	b.requests = nil
	opts.DuplicateSegmentsTo.SegmentPrefix = "new/"
	must(t, src.CopyTo(t.Context(), dst, opts, nil))
	if len(b.requests) != 5 || b.requests[0].URL.Query().Get("prefix") != "old/" ||
		b.requests[2].Method != "COPY" || b.requests[2].Header.Get("Destination") != "files/new/0000000000000001" ||
		b.requests[4].Method != http.MethodPut || b.requests[4].Header.Get("X-Object-Manifest") != "files/new/" {
		t.Fatalf("unexpected DLO copy sequence: %v", b.requests)
	}
}
