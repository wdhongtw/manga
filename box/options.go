package box

type normalizeConfig struct {
	overrideMetadata bool
	strictImages     bool
}

// NormalizeOption configures RawFolder.Normalize and Cbz.Normalize.
type NormalizeOption func(*normalizeConfig)

// WithOverrideMetadata forces Normalize to write the caller-supplied
// fallbackMetadata even if the source already contains a ComicInfo.xml.
func WithOverrideMetadata() NormalizeOption {
	return func(c *normalizeConfig) {
		c.overrideMetadata = true
	}
}

// WithStrictImages causes Normalize to return ErrUnsupportedFile instead of
// skipping non-image, non-junk files.
func WithStrictImages() NormalizeOption {
	return func(c *normalizeConfig) {
		c.strictImages = true
	}
}

func applyNormalizeOptions(opts []NormalizeOption) normalizeConfig {
	var cfg normalizeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

type extractConfig struct {
	overwrite bool
}

// ExtractOption configures NormalizedCbz.Extract.
type ExtractOption func(*extractConfig)

// WithOverwriteExtract allows Extract to write into an existing destination
// directory instead of returning ErrDirExists.
func WithOverwriteExtract() ExtractOption {
	return func(c *extractConfig) {
		c.overwrite = true
	}
}

func applyExtractOptions(opts []ExtractOption) extractConfig {
	var cfg extractConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}
