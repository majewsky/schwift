// SPDX-License-Identifier: Apache-2.0

package schwift

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
)

// ArchivedVersions lists the older copies of this object stored by Swift's
// X-Versions-Location or X-History-Location feature. The returned iterator
// lists actual objects in the archive container, oldest first. It does not
// include the current object. With X-History-Location, use NextPageDetailed
// and [ObjectInfo.IsDeleteMarker] to distinguish deletions from empty files.
//
// This may issue a HEAD request on the container. It returns
// [ErrNoVersionArchive] if neither header is set. For containers using
// X-Versions-Enabled, use [Object.Versions] instead.
func (o *Object) ArchivedVersions(ctx context.Context) (*ObjectIterator, error) {
	headers, err := o.c.Headers(ctx)
	if err != nil {
		return nil, err
	}
	location := cmp.Or(headers.VersionsLocation().Get(), headers.HistoryLocation().Get())
	if location == "" {
		return nil, ErrNoVersionArchive
	}
	archive, err := url.PathUnescape(location)
	if err != nil {
		return nil, err
	}

	iter := o.c.a.Container(archive).Objects()
	// Swift prefixes the full object name with its UTF-8 byte length in hex.
	iter.Prefix = fmt.Sprintf("%03x%s/", len(o.name), o.name)
	return iter, nil
}

// IsDeleteMarker reports whether this entry records a deletion in a version listing.
func (info ObjectInfo) IsDeleteMarker() bool {
	return info.ContentType == "application/x-deleted;swift_versions_deleted=1"
}

// ObjectVersion describes a single entry returned by [Object.Versions].
// ObjectInfo.Object refers to the current object. Use Download on the
// version to retrieve that particular copy.
type ObjectVersion struct {
	ObjectInfo
	// VersionID is opaque. The literal string "null" identifies a copy
	// written while versioning was disabled.
	VersionID string
	IsLatest  bool
}

// Download retrieves this version without changing the current object's
// cached headers. A delete marker has no content to download.
func (v ObjectVersion) Download(ctx context.Context, opts *RequestOptions) DownloadedObject {
	opts = cloneRequestOptions(opts, nil)
	opts.Values.Set("version-id", v.VersionID)
	return v.Object.Container().Object(v.Object.Name()).Download(ctx, opts)
}

// ObjectVersionIterator lists versions of a single object, newest first.
// Use [Object.Versions] to construct one.
type ObjectVersionIterator struct {
	Object *Object
	// Options supplies additional headers and query parameters for listing.
	Options *RequestOptions

	marker string
	eof    bool
}

// Versions returns an iterator for Swift's object versioning API
// (X-Versions-Enabled). The listing includes the current version and
// delete markers. For a separate archive container, use [Object.ArchivedVersions].
//
//	versions, err := obj.Versions().Collect(ctx)
func (o *Object) Versions() *ObjectVersionIterator {
	return &ObjectVersionIterator{Object: o}
}

// NextPage fetches up to limit versions. A negative limit uses the server's
// page size. An empty page indicates the end of the listing.
func (i *ObjectVersionIterator) NextPage(ctx context.Context, limit int) ([]ObjectVersion, error) {
	if i.eof || limit == 0 {
		return nil, nil
	}

	// Swift paginates by both name and version. A marker without its
	// version_marker would skip all remaining versions of this object.
	opts := cloneRequestOptions(i.Options, nil)
	opts.Values.Set("versions", "")
	opts.Values.Del("version_marker")
	opts.Values.Del("delimiter")
	opts.Values.Del("reverse")
	listing := i.Object.Container().Objects()
	listing.Options = opts
	listing.Prefix = i.Object.Name()
	base := listing.getBase()
	if i.marker == "null" {
		// Swift 2.27 skips all older versions for version_marker=null.
		// Read past the unversioned current copy to get a usable marker.
		if limit == 1 {
			limit = 2
		}
	} else if i.marker != "" {
		base.setMarker(listing.Prefix)
		opts.Values.Set("version_marker", i.marker)
	}
	var document []struct {
		objectListingEntry
		VersionID string `json:"version_id"`
		IsLatest  bool   `json:"is_latest"`
	}
	if err := base.nextPageDetailed(ctx, limit, &document); err != nil {
		return nil, err
	}
	if i.marker == "null" && len(document) > 0 && document[0].Name == listing.Prefix {
		if document[0].VersionID != "null" {
			return nil, errors.New("current object version changed during listing")
		}
		document = document[1:]
	}

	page := make([]ObjectVersion, 0, len(document))
	for idx, data := range document {
		// A prefix query can also return longer names. The exact match
		// sorts first, so no later page can contain another match.
		if data.Name != listing.Prefix {
			break
		}
		if data.VersionID == "" {
			// Older clusters can ignore ?versions and send a normal listing.
			return nil, ErrNotSupported
		}
		info, err := data.info(listing.Container, idx)
		if err != nil {
			return nil, err
		}
		page = append(page, ObjectVersion{
			ObjectInfo: info,
			VersionID:  data.VersionID,
			// Swift can mark a delete marker as latest again at a page boundary.
			IsLatest: data.IsLatest && i.marker == "" && idx == 0,
		})
	}
	if len(page) == 0 || len(page) < len(document) {
		i.eof = true
	} else {
		next := page[len(page)-1].VersionID
		if next == i.marker {
			return nil, errors.New("object version listing did not advance the version marker")
		}
		i.marker = next
	}
	return page, nil
}

// Foreach calls callback once for every version until the listing ends
// or a request or callback returns an error.
func (i *ObjectVersionIterator) Foreach(ctx context.Context, callback func(ObjectVersion) error) error {
	for {
		page, err := i.NextPage(ctx, -1)
		if err != nil || len(page) == 0 {
			return err
		}
		for _, v := range page {
			if err := callback(v); err != nil {
				return err
			}
		}
	}
}

// Collect retrieves all remaining versions, handling pagination as needed.
func (i *ObjectVersionIterator) Collect(ctx context.Context) ([]ObjectVersion, error) {
	var versions []ObjectVersion
	err := i.Foreach(ctx, func(v ObjectVersion) error {
		versions = append(versions, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return versions, nil
}
