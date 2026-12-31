// SPDX-License-Identifier: Apache-2.0

package schwift

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type versionBackend func(*http.Request) *http.Response

func (versionBackend) EndpointURL() string                            { return "https://example.org/v1/AUTH_test/" }
func (versionBackend) Clone(string) Backend                           { panic("unexpected account switch") }
func (b versionBackend) Do(req *http.Request) (*http.Response, error) { return b(req), nil }

func versionResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestArchivedVersions(t *testing.T) {
	for _, header := range []string{"X-Versions-Location", "X-History-Location"} {
		t.Run(header, func(t *testing.T) {
			account, err := InitializeAccount(versionBackend(func(req *http.Request) *http.Response {
				if req.Method == http.MethodHead {
					resp := versionResponse("")
					resp.StatusCode = http.StatusNoContent
					resp.Header.Set(header, "old%20copies+%25")
					return resp
				}
				if req.URL.Path != "/v1/AUTH_test/old copies+%/" || req.URL.Query().Get("prefix") != "009猫/a+% &/" {
					t.Fatalf("bad archive request: %s", req.URL)
				}
				return versionResponse(`[{"name":"009猫/a+% &/123.00000","last_modified":"2025-04-03T10:20:30.123456"}]`)
			}))
			must(t, err)
			versions, err := account.Container("src").Object("猫/a+% &").ArchivedVersions(t.Context())
			must(t, err)
			page, err := versions.NextPageDetailed(t.Context(), 1)
			must(t, err)
			if len(page) != 1 || page[0].Object.FullName() != "old copies+%/009猫/a+% &/123.00000" {
				t.Fatalf("unexpected archived object: %+v", page)
			}
		})
	}
}

func TestObjectVersions(t *testing.T) {
	const name = "foo/猫+%"
	calls := 0
	account, err := InitializeAccount(versionBackend(func(req *http.Request) *http.Response {
		q := req.URL.Query()
		if req.URL.Path == "/v1/AUTH_test/c/"+name {
			if q.Get("version-id") != "null" || req.Header.Get("X-Test") != "yes" {
				t.Fatalf("bad version download: %s", req.URL)
			}
			return versionResponse("latest")
		}
		if q.Get("prefix") != name || !q.Has("versions") || q.Get("format") != "json" || req.Header.Get("X-Test") != "yes" {
			t.Fatalf("bad version listing: %s", req.URL)
		}
		calls++
		switch calls {
		case 1:
			if q.Get("limit") != "1" || q.Has("marker") || q.Has("version_marker") {
				t.Fatalf("unexpected initial marker: %s", req.URL)
			}
			return versionResponse(`[{"name":"foo/猫+%","version_id":"null","is_latest":true,"bytes":6,"hash":"abc","last_modified":"2025-04-03T10:20:30.123456"}]`)
		case 2:
			if q.Get("limit") != "2" || q.Has("marker") || q.Has("version_marker") {
				t.Fatalf("bad continuation: %s", req.URL)
			}
			// Swift can mark the first delete marker on a later page as latest.
			return versionResponse(`[{"name":"foo/猫+%","version_id":"null"},{"name":"foo/猫+%","version_id":"123.45000","content_type":"application/x-deleted;swift_versions_deleted=1","is_latest":true,"last_modified":"2025-04-02T10:20:30.123456"}]`)
		case 3:
			if q.Get("marker") != name || q.Get("version_marker") != "123.45000" {
				t.Fatalf("bad continuation: %s", req.URL)
			}
			return versionResponse(`[{"name":"foo/猫+%2","version_id":"123.00000","is_latest":true}]`)
		default:
			t.Fatal("request after end of listing")
			return nil
		}
	}))
	must(t, err)
	opts := &RequestOptions{Headers: Headers{"X-Test": "yes"}, Values: url.Values{"marker": {"stale"}, "version_marker": {"stale"}}}
	iter := account.Container("c").Object(name).Versions()
	iter.Options = opts
	page, err := iter.NextPage(t.Context(), 1)
	must(t, err)
	if len(page) != 1 || !page[0].IsLatest || page[0].VersionID != "null" || page[0].SizeBytes != 6 || page[0].Etag != "abc" {
		t.Fatalf("unexpected current version: %+v", page)
	}
	body, err := page[0].Download(t.Context(), opts).AsString()
	must(t, err)
	if body != "latest" || page[0].Object.headers != nil {
		t.Fatal("version download changed the object's cached headers")
	}
	page, err = iter.NextPage(t.Context(), 1)
	must(t, err)
	if len(page) != 1 || page[0].IsLatest || !page[0].IsDeleteMarker() {
		t.Fatalf("unexpected delete marker: %+v", page)
	}
	for range 2 {
		page, err = iter.NextPage(t.Context(), 1)
		must(t, err)
		if len(page) != 0 {
			t.Fatalf("expected end of listing, got %+v", page)
		}
	}
	if calls != 3 || len(opts.Values) != 2 || opts.Values.Get("marker") != "stale" || opts.Values.Get("version_marker") != "stale" {
		t.Fatalf("calls=%d, original options=%+v", calls, opts)
	}
}

func TestNoVersionArchive(t *testing.T) {
	account, err := InitializeAccount(versionBackend(func(*http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}
	}))
	must(t, err)
	_, err = account.Container("c").Object("x").ArchivedVersions(t.Context())
	if !errors.Is(err, ErrNoVersionArchive) {
		t.Fatalf("expected ErrNoVersionArchive, got %v", err)
	}
}

func TestVersionListingErrors(t *testing.T) {
	body := `[{"name":"x","last_modified":"2025-04-03T10:20:30.123456"}]`
	account, err := InitializeAccount(versionBackend(func(*http.Request) *http.Response {
		return versionResponse(body)
	}))
	must(t, err)
	obj := account.Container("c").Object("x")
	_, err = obj.Versions().Collect(t.Context())
	if !errors.Is(err, ErrNotSupported) {
		t.Fatalf("expected ErrNotSupported for a plain listing, got %v", err)
	}

	body = `[{"name":"x","version_id":"123.45000","last_modified":"2025-04-03T10:20:30.123456"}]`
	stop := errors.New("stop")
	err = obj.Versions().Foreach(t.Context(), func(ObjectVersion) error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("expected callback error, got %v", err)
	}
	iter := obj.Versions()
	_, err = iter.NextPage(t.Context(), 1)
	must(t, err)
	if _, err = iter.NextPage(t.Context(), 1); err == nil {
		t.Fatal("expected an error when the server repeats the same page")
	}
}
