/*
Package box handles CBZ container normalization and metadata I/O.

The library models three distinct states with separate path-based handle types:

  - RawFolder: a directory containing comic images and an optional
    ComicInfo.xml file.
  - Cbz: an ordinary CBZ archive in any valid ZIP layout or compression.
  - NormalizedCbz: a strictly normalized CBZ archive with all entries
    stored uncompressed (STORE), sorted naturally, free of OS junk or gaps,
    using ZIP64 on demand, and placing a single root ComicInfo.xml at the
    physical tail and final Central Directory entry.

Keeping these three states as separate Go types lets the compiler enforce
that metadata updates only run on NormalizedCbz. Because ComicInfo.xml sits at
the physical tail of a NormalizedCbz, WriteMetadata rewrites only the metadata
entry, Central Directory, and EOCD in O(K+C) time without moving image bytes.

Handles hold file paths rather than open file descriptors, so callers do not
need to Close them.

This package intentionally operates as a pure container layer:

  - Metadata is read and written as raw []byte without parsing or validating
    ComicInfo XML schemas. Callers inject fallback metadata bytes during
    RawFolder.Normalize and Cbz.Normalize (passing nil or empty []byte writes a
    0-byte ComicInfo.xml if the source lacks one).
  - WriteMetadata performs direct in-place WriteAt + Truncate + Sync without
    creating sidecar WAL or backup files; crash recovery is left to callers.
*/
package box
