package analyze

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Price is USD per million tokens. Write may be nil (cache writes then price at the input rate, flagged approximate).
type Price struct {
	In, Read, Out float64
	Write         *float64
}

// Prices maps "provider/model" to a price. There is deliberately no built-in price list: prices come from the CSV the
// user fills in from the providers' official pricing pages.
type Prices map[string]Price

const PricesHeader = "provider,model,input_per_mtok,cached_read_per_mtok,output_per_mtok,cache_write_per_mtok"

func (p Prices) Lookup(provider, model string) (Price, bool) {
	v, ok := p[provider+"/"+model]
	return v, ok
}

// LoadPrices reads the simple price CSV. Lines starting with # are ignored. It also returns reasons why the file looks
// like a template or placeholder (the report then prints a loud banner): a file name containing template/example/
// placeholder/synthetic/demo, a comment containing SYNTHETIC or PLACEHOLDER, REPLACE_ME rows (skipped, not used), or rows
// whose input, cached read and output prices are all zero.
func LoadPrices(path string) (Prices, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var reasons []string
	lowerName := strings.ToLower(filepath.Base(path))
	for _, w := range []string{"template", "example", "placeholder", "synthetic", "demo"} {
		if strings.Contains(lowerName, w) {
			reasons = append(reasons, fmt.Sprintf("the price file is named %q", filepath.Base(path)))
			break
		}
	}
	out := Prices{}
	sc := bufio.NewScanner(f)
	header := false
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if u := strings.ToUpper(line); strings.Contains(u, "SYNTHETIC") || strings.Contains(u, "PLACEHOLDER") {
				reasons = append(reasons, "the price file is marked SYNTHETIC or PLACEHOLDER in a comment")
			}
			continue
		}
		if !header {
			if line != PricesHeader {
				return nil, nil, fmt.Errorf("%s line %d: expected header %s", path, n, PricesHeader)
			}
			header = true
			continue
		}
		c := strings.Split(line, ",")
		if len(c) != 6 {
			return nil, nil, fmt.Errorf("%s line %d: expected 6 columns", path, n)
		}
		if strings.HasPrefix(c[0], "REPLACE_ME") || strings.HasPrefix(c[1], "REPLACE_ME") {
			reasons = append(reasons, "the price file still contains REPLACE_ME placeholder rows (they are ignored)")
			continue
		}
		num := func(s, name string) (float64, error) {
			v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil || v < 0 {
				return 0, fmt.Errorf("%s line %d: %s must be a number >= 0", path, n, name)
			}
			return v, nil
		}
		var p Price
		if p.In, err = num(c[2], "input_per_mtok"); err != nil {
			return nil, nil, err
		}
		if p.Read, err = num(c[3], "cached_read_per_mtok"); err != nil {
			return nil, nil, err
		}
		if p.Out, err = num(c[4], "output_per_mtok"); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(c[5]) != "" {
			w, err := num(c[5], "cache_write_per_mtok")
			if err != nil {
				return nil, nil, err
			}
			p.Write = &w
		}
		if p.In == 0 && p.Read == 0 && p.Out == 0 {
			reasons = append(reasons, fmt.Sprintf("row %s/%s has all-zero prices", strings.TrimSpace(c[0]), strings.TrimSpace(c[1])))
		}
		out[strings.TrimSpace(c[0])+"/"+strings.TrimSpace(c[1])] = p
	}
	if !header {
		return nil, nil, fmt.Errorf("%s: missing header %s", path, PricesHeader)
	}
	return out, dedupe(reasons), sc.Err()
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (p Price) writeRate() float64 {
	if p.Write != nil {
		return *p.Write
	}
	return p.In
}
