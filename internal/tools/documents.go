package tools

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Extract local text and cached cell values only. No macros, formulas, URLs
// or embedded programs are evaluated and no archive members go to disk.
type SheetOptions struct{ Sheet, Range string }

const documentBudget = 16 << 20

func documentType(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".docx", ".pptx", ".xlsx", ".odt", ".odp", ".ods":
		return true
	}
	return false
}
func cell(s string) (int, int) {
	col := 0
	s = strings.ToUpper(strings.TrimSpace(s))
	for len(s) > 0 && s[0] >= 'A' && s[0] <= 'Z' {
		col = col*26 + int(s[0]-'A') + 1
		if col > 16384 {
			return 0, 0
		}
		s = s[1:]
	}
	row, err := strconv.Atoi(s)
	if err != nil || row < 1 || row > 1048576 {
		return 0, 0
	}
	return col, row
}
func documentText(path string, opt SheetOptions) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > 64<<20 {
		return "", errors.New("expected a regular Office or OpenDocument file up to 64 MiB")
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer z.Close()
	ext := strings.ToLower(filepath.Ext(path))
	var loX, loY, hiX, hiY int
	if opt.Range != "" {
		left, right, ok := strings.Cut(opt.Range, ":")
		if !ok {
			right = left
		}
		loX, loY = cell(left)
		hiX, hiY = cell(right)
		if ext != ".xlsx" || loX == 0 || loY == 0 || hiX < loX || hiY < loY {
			return "", errors.New("expected an XLSX range like A1:C20")
		}
	}
	if opt.Sheet != "" && ext != ".xlsx" {
		return "", errors.New("sheet selection requires XLSX")
	}
	var parts []*zip.File
	var shared []string
	var names []string
	var ids []string
	byPart := map[string]string{}
	for _, f := range z.File {
		n := f.Name
		if ext == ".xlsx" && (n == "xl/workbook.xml" || n == "xl/_rels/workbook.xml.rels" || n == "xl/sharedStrings.xml" || strings.HasPrefix(n, "xl/worksheets/sheet") && strings.HasSuffix(n, ".xml")) ||
			ext == ".docx" && n == "word/document.xml" || strings.HasPrefix(ext, ".od") && n == "content.xml" ||
			ext == ".pptx" && strings.HasPrefix(n, "ppt/slides/slide") && strings.HasSuffix(n, ".xml") {
			parts = append(parts, f)
		}
	}
	// Shared strings and the workbook precede worksheets. Sort sheet/slide
	// numbers naturally so that 10 follows 9.
	sort.Slice(parts, func(i, j int) bool {
		a, b := parts[i].Name, parts[j].Name
		if a == "xl/_rels/workbook.xml.rels" || b == "xl/_rels/workbook.xml.rels" {
			return a == "xl/_rels/workbook.xml.rels" && a != b
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	})
	var out strings.Builder
	remaining := int64(documentBudget)
	found := false
	for _, part := range parts {
		if part.UncompressedSize64 > uint64(remaining) {
			return "", errors.New("document exceeds decompression budget")
		}
		remaining -= int64(part.UncompressedSize64)
		sheet := strings.HasPrefix(part.Name, "xl/worksheets/")
		if sheet {
			label := strings.TrimSuffix(filepath.Base(part.Name), ".xml")
			num, _ := strconv.Atoi(strings.TrimPrefix(label, "sheet"))
			if id := byPart[part.Name]; id != "" {
				for i, rel := range ids {
					if rel == id {
						num = i + 1
						break
					}
				}
			}
			if num > 0 && num <= len(names) {
				label = names[num-1]
			}
			if opt.Sheet != "" && !strings.EqualFold(opt.Sheet, label) && opt.Sheet != strconv.Itoa(num) {
				continue
			}
			fmt.Fprintf(&out, "[%s]\n", label)
		}
		if sheet || ext != ".xlsx" {
			found = true
		}
		reader, err := part.Open()
		if err != nil {
			return "", err
		}
		err = func() error {
			defer reader.Close()
			dec := xml.NewDecoder(io.LimitReader(reader, int64(part.UncompressedSize64)+1))
			var mode, ref string
			var buf strings.Builder
			skip := false
			depth := 0
			for {
				tok, err := dec.Token()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
				switch v := tok.(type) {
				case xml.StartElement:
					attr := func(name string) string {
						for _, a := range v.Attr {
							if a.Name.Local == name {
								return a.Value
							}
						}
						return ""
					}
					switch v.Name.Local {
					case "Relationship":
						if part.Name == "xl/_rels/workbook.xml.rels" && attr("TargetMode") != "External" {
							target := strings.TrimPrefix(attr("Target"), "/")
							if !strings.HasPrefix(target, "xl/") {
								target = "xl/" + target
							}
							byPart[target] = attr("Id")
						}
					case "sheet":
						if part.Name == "xl/workbook.xml" {
							names = append(names, attr("name"))
							ids = append(ids, attr("id"))
						}
					case "si":
						buf.Reset()
					case "c":
						ref, mode = attr("r"), attr("t")
						x, y := cell(ref)
						skip = opt.Range != "" && (x < loX || x > hiX || y < loY || y > hiY)
						buf.Reset()
					case "p", "t", "v":
						depth++
					case "tab":
						out.WriteByte('\t')
					}
				case xml.CharData:
					if depth > 0 {
						if ext == ".xlsx" {
							buf.Write(v)
						} else {
							out.Write(v)
						}
					}
				case xml.EndElement:
					switch v.Name.Local {
					case "p", "t", "v":
						depth--
						if v.Name.Local == "p" {
							out.WriteByte('\n')
						}
					case "si":
						shared = append(shared, buf.String())
					case "c":
						if sheet && !skip {
							value := buf.String()
							if mode == "s" {
								i, e := strconv.Atoi(value)
								if e != nil || i < 0 || i >= len(shared) {
									return errors.New("invalid shared string index")
								}
								value = shared[i]
							}
							fmt.Fprintf(&out, "%s=%s\t", ref, value)
						}
					case "row":
						if sheet {
							out.WriteByte('\n')
						}
					}
				}
				if out.Len() > documentBudget {
					return errors.New("document exceeds extracted text budget")
				}
			}
		}()
		if err != nil {
			return "", err
		}
	}
	if !found {
		return "", errors.New("document or requested sheet not found")
	}
	return out.String(), nil
}
