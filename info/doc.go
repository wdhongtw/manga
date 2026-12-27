/*
Package info reads and writes a strict static subset of Anansi Project's
ComicInfo.xml format.

The package follows a lenient-read, strict-write contract:

  - Parse accepts arbitrary element order, UTF-8/UTF-16 BOMs, common encodings
    (UTF-8, US-ASCII, ISO-8859-1, UTF-16), CRLF line endings, empty tags,
    ComicInfo sentinel values (-1), case variants, and malformed field values.
    As long as the XML itself is well-formed and rooted at ComicInfo, invalid
    individual fields degrade to unset with structured Warning entries instead
    of aborting parsing.
  - Marshal strictly validates every populated field (including UTF-8, XML 1.0
    characters, 32-bit xs:int bounds, calendar dates, and canonical trimming),
    omits all unset fields, and writes elements in the exact ComicInfo v2.1
    Draft xs:sequence order.

A small, static set of non-controversial bibliographic fields is modeled
directly: Title, Series, Number, Count, Summary, Notes, Year, Month, Day,
Writer, Penciller, Translator, Publisher, Genre, and LanguageIso.
Volatile ratings (CommunityRating), external links or retail codes (Web, GTIN),
free-form scraper labels (Tags), regional/ambiguous enums (AgeRating, Manga,
BlackAndWhite), US-comic-specific fields (Volume, AlternateSeries, Imprint,
Teams, Locations, StoryArc), PageCount, and Pages are intentionally excluded
from the core struct.

Any out-of-subset XML child elements encountered during Parse are retained in
ComicInfo.Unknown (carrying required in-scope namespace declarations). Marshal
drops Unknown elements by default to keep output clean and within the strict
subset, or writes them back in canonical v2.1 order when WithPreserveUnknown
is passed.

Comma-separated fields (Writer, Penciller, Translator, Genre) stay raw
strings on ComicInfo because ComicInfo.xml has no comma-escaping rule;
SplitList and JoinList helpers are provided for convenience.

This package intentionally operates only on in-memory XML bytes and io.Reader,
staying decoupled from CBZ archive handling in github.com/wdhongtw/manga/box.
*/
package info
