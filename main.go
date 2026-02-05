package main

import (
	"bufio"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"

	"golang.org/x/net/html/charset"
	"golang.org/x/sync/errgroup"
	txunicode "golang.org/x/text/encoding/unicode"
)

var encRegex = regexp.MustCompile(`(?i)encoding\s*=\s*["']([^"']+)["']`)

func isWhitespace(data []byte) bool {
	for _, b := range data {
		if !unicode.IsSpace(rune(b)) {
			return false
		}
	}
	return true
}

func findEncoding(preview []byte) string {
	// 1. Check for BOMs
	if len(preview) >= 3 && preview[0] == 0xEF && preview[1] == 0xBB && preview[2] == 0xBF {
		return "utf-8"
	}
	if len(preview) >= 2 {
		if (preview[0] == 0xFE && preview[1] == 0xFF) || (preview[0] == 0xFF && preview[1] == 0xFE) {
			return "utf-16"
		}
	}

	// 2. Look for encoding="..." in the first chunk
	match := encRegex.FindSubmatch(preview)
	if len(match) > 1 {
		return strings.ToLower(string(match[1]))
	}

	// 3. Default to UTF-8
	return "utf-8"
}

type Config struct {
	Path      string
	Filter    string
	OutputDir string
	NoBackup  bool
	Indent    string
	NoPretty  bool
	Recursive bool
	DryRun    bool
	Workers   int
}

func main() {
	cfg := Config{}
	flag.StringVar(&cfg.Path, "path", ".", "Folder path to scan for XML files")
	flag.StringVar(&cfg.Filter, "filter", ".xml", "File name filter (suffix)")
	flag.StringVar(&cfg.OutputDir, "out", "", "Target folder for output files (if empty, replaces original)")
	flag.BoolVar(&cfg.NoBackup, "nobackup", false, "Do not create a .bak file before overwriting")
	flag.StringVar(&cfg.Indent, "indent", "  ", "Indentation string")
	flag.BoolVar(&cfg.NoPretty, "no-pretty", false, "Disable pretty printing (only removes blank lines)")
	flag.BoolVar(&cfg.Recursive, "recursive", true, "Search subdirectories recursively")
	flag.BoolVar(&cfg.DryRun, "dry-run", false, "Print plans without making changes")
	flag.IntVar(&cfg.Workers, "workers", runtime.NumCPU(), "Number of parallel workers")

	// Custom usage/help message
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "XML Post Processor (XPP) Utility\n")
		fmt.Fprintf(os.Stderr, "Usage: xpp.exe [options]\n\n")
		fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  xpp.exe -path ./data\n")
		fmt.Fprintf(os.Stderr, "  xpp.exe -path ./input -out ./output -nobackup\n")
		fmt.Fprintf(os.Stderr, "  xpp.exe -path ./data -workers 8\n")
	}

	// Handle /? as a help flag (common in Windows)
	for _, arg := range os.Args {
		if arg == "/?" {
			flag.Usage()
			os.Exit(0)
		}
	}

	flag.Parse()

	err := processDir(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func processDir(cfg Config) error {
	absPath, err := filepath.Abs(cfg.Path)
	if err != nil {
		return err
	}

	// Create a channel for file paths
	files := make(chan string, 100)
	g := new(errgroup.Group)

	// Start workers
	for i := 0; i < cfg.Workers; i++ {
		g.Go(func() error {
			for path := range files {
				if err := processFile(path, cfg); err != nil {
					return fmt.Errorf("error processing %s: %w", path, err)
				}
			}
			return nil
		})
	}

	// Walk directory and send files to channel
	walkErr := filepath.WalkDir(absPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if !cfg.Recursive && path != absPath {
				return filepath.SkipDir
			}
			return nil
		}

		if strings.HasSuffix(strings.ToLower(d.Name()), strings.ToLower(cfg.Filter)) {
			files <- path
		}

		return nil
	})

	close(files)

	// Wait for workers and check for errors
	if err := g.Wait(); err != nil {
		return err
	}

	return walkErr
}

func processFile(filePath string, cfg Config) error {
	fmt.Printf("Processing: %s\n", filePath)

	if cfg.DryRun {
		fmt.Println("  [Dry Run] skipping changes.")
		return nil
	}

	// 1. Detect encoding and open reader
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}

	br := bufio.NewReader(f)
	preview, _ := br.Peek(4096)
	encName := findEncoding(preview)
	fmt.Printf("  Detected encoding: %s\n", encName)

	e, _ := charset.Lookup(encName)
	if e == nil {
		fmt.Printf("  Warning: unknown encoding '%s', falling back to UTF-8\n", encName)
		e = txunicode.UTF8
	}

	// 2. Prepare output
	var outPath string
	if cfg.OutputDir != "" {
		rel, _ := filepath.Rel(cfg.Path, filePath)
		outPath = filepath.Join(cfg.OutputDir, rel)
		err = os.MkdirAll(filepath.Dir(outPath), 0755)
		if err != nil {
			f.Close()
			return err
		}
	} else {
		outPath = filePath
	}

	// 3. Process into temp file
	tmpFile, err := os.CreateTemp(filepath.Dir(outPath), "xpp-*.xml")
	if err != nil {
		f.Close()
		return err
	}
	tmpName := tmpFile.Name()
	defer os.Remove(tmpName)

	// Use the original encoding for both decoding (via CharsetReader in cleanXML)
	// and encoding (via wrapping the output writer).
	// This ensures we "leave the encoding as it is".
	writer := e.NewEncoder().Writer(tmpFile)
	err = cleanXMLWithConfig(br, writer, cfg)

	tmpFile.Close()
	f.Close() // Close input file before renaming
	if err != nil {
		return fmt.Errorf("failed to process XML: %v", err)
	}

	// 4. Handle backup and swap
	if cfg.OutputDir == "" && !cfg.NoBackup {
		bakPath := filePath + ".bak"
		_ = os.Remove(bakPath) // Ignore error if not exists
		if err := os.Rename(filePath, bakPath); err != nil {
			return fmt.Errorf("failed to create backup: %w", err)
		}
	}

	if err := os.Rename(tmpName, outPath); err != nil {
		return fmt.Errorf("failed to save output to %s: %w", outPath, err)
	}

	fmt.Println("  Done.")
	return nil
}

func cleanXMLWithConfig(r io.Reader, w io.Writer, cfg Config) error {
	decoder := xml.NewDecoder(r)
	decoder.CharsetReader = charset.NewReaderLabel

	encoder := xml.NewEncoder(w)
	if !cfg.NoPretty {
		encoder.Indent("", cfg.Indent)
	}

	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		// Remove whitespace-only text nodes
		if charData, ok := token.(xml.CharData); ok {
			if isWhitespace(charData) {
				continue
			}
		}

		err = encoder.EncodeToken(token)
		if err != nil {
			return err
		}
	}

	return encoder.Flush()
}
