package box

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func createBenchArchive(b *testing.B, dir string, numImages int, imageBytes int) (*NormalizedCbz, string) {
	b.Helper()
	path := filepath.Join(dir, fmt.Sprintf("bench_k%d_s%d.cbz", numImages, numImages*imageBytes))
	f, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	w := newNormalizedWriter(f)
	imgPayload := make([]byte, imageBytes)
	for i := range imgPayload {
		imgPayload[i] = byte((i*31 + i/257) & 0xff)
	}
	for i := 0; i < numImages; i++ {
		name := fmt.Sprintf("page_%04d.jpg", i)
		if err := w.writeBytesEntry(name, 0, 33, imgPayload); err != nil {
			f.Close()
			b.Fatal(err)
		}
	}
	initMeta := bytes.Repeat([]byte("<Tag>init</Tag>"), 256) // ~3.8 KiB
	if err := w.writeBytesEntry(MetadataFilename, 0, 33, initMeta); err != nil {
		f.Close()
		b.Fatal(err)
	}
	if err := w.finish(); err != nil {
		f.Close()
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	norm, err := OpenNormalizedCbz(path)
	if err != nil {
		b.Fatal(err)
	}
	return norm, path
}

// BenchmarkWriteMetadata_ByArchiveSize holds K=100 pages constant while scaling
// total archive size S from 10 MiB to 200 MiB, demonstrating O(K+C)
// independence from image payload size S.
func BenchmarkWriteMetadata_ByArchiveSize(b *testing.B) {
	const k = 100
	sizesMiB := []int{10, 50, 200}
	metaA := bytes.Repeat([]byte("<Tag>alpha</Tag>"), 256) // ~4 KiB
	metaB := bytes.Repeat([]byte("<Tag>bravo!</Tag>"), 256)

	for _, totalMiB := range sizesMiB {
		b.Run(fmt.Sprintf("S=%dMiB_K=%d", totalMiB, k), func(b *testing.B) {
			norm, path := createBenchArchive(b, b.TempDir(), k, (totalMiB*1024*1024)/k)

			// Estimate bytes written per op (tail XML + CD + EOCD).
			f, _ := os.Open(path)
			st, _ := f.Stat()
			layout, _ := inspectArchive(f, st.Size(), false)
			f.Close()
			tailBytes := float64(st.Size()) - float64(layout.metaEntry.localHeaderOff)

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				payload := metaA
				if i%2 == 1 {
					payload = metaB
				}
				if err := norm.WriteMetadata(payload); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(tailBytes, "bytes-written/op")
		})
	}
}

// BenchmarkStdlibRewrite_ByArchiveSize provides an O(S) baseline using Go's
// archive/zip Writer.Copy across the same archive sizes for direct comparison.
func BenchmarkStdlibRewrite_ByArchiveSize(b *testing.B) {
	const k = 100
	sizesMiB := []int{10, 50, 200}
	meta := bytes.Repeat([]byte("<Tag>alpha</Tag>"), 256)

	for _, totalMiB := range sizesMiB {
		b.Run(fmt.Sprintf("S=%dMiB_K=%d", totalMiB, k), func(b *testing.B) {
			dir := b.TempDir()
			_, srcPath := createBenchArchive(b, dir, k, (totalMiB*1024*1024)/k)
			st, _ := os.Stat(srcPath)
			totalBytes := float64(st.Size())

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tmpPath := filepath.Join(dir, "rewrite.tmp")
				r, err := zip.OpenReader(srcPath)
				if err != nil {
					b.Fatal(err)
				}
				out, err := os.Create(tmpPath)
				if err != nil {
					r.Close()
					b.Fatal(err)
				}
				zw := zip.NewWriter(out)
				for _, f := range r.File {
					if f.Name == MetadataFilename {
						continue
					}
					if err := zw.Copy(f); err != nil {
						b.Fatal(err)
					}
				}
				mw, err := zw.CreateHeader(&zip.FileHeader{Name: MetadataFilename, Method: zip.Store})
				if err != nil {
					b.Fatal(err)
				}
				if _, err := mw.Write(meta); err != nil {
					b.Fatal(err)
				}
				if err := zw.Close(); err != nil {
					b.Fatal(err)
				}
				if err := out.Sync(); err != nil {
					b.Fatal(err)
				}
				_ = out.Close()
				_ = r.Close()
				if err := os.Rename(tmpPath, srcPath); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(totalBytes, "bytes-written/op")
		})
	}
}

// BenchmarkWriteMetadata_ByEntryCount scales K from 50 to 2,000 entries to
// measure the linear O(K+C) cost of rewriting Central Directory headers.
func BenchmarkWriteMetadata_ByEntryCount(b *testing.B) {
	entryCounts := []int{50, 500, 2000}
	meta := bytes.Repeat([]byte("<Tag>entry-scale</Tag>"), 180) // ~4 KiB

	for _, k := range entryCounts {
		b.Run(fmt.Sprintf("K=%d", k), func(b *testing.B) {
			norm, _ := createBenchArchive(b, b.TempDir(), k, 1024)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := norm.WriteMetadata(meta); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkReadMetadata_NormalizedCbz(b *testing.B) {
	for _, totalMiB := range []int{10, 200} {
		b.Run(fmt.Sprintf("S=%dMiB_K=100", totalMiB), func(b *testing.B) {
			norm, _ := createBenchArchive(b, b.TempDir(), 100, (totalMiB*1024*1024)/100)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := norm.ReadMetadata(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkIsNormalized_NormalizedCbz(b *testing.B) {
	for _, totalMiB := range []int{10, 200} {
		b.Run(fmt.Sprintf("S=%dMiB_K=100", totalMiB), func(b *testing.B) {
			norm, _ := createBenchArchive(b, b.TempDir(), 100, (totalMiB*1024*1024)/100)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ok, err := norm.IsNormalized()
				if err != nil || !ok {
					b.Fatalf("IsNormalized = (%v, %v)", ok, err)
				}
			}
		})
	}
}
