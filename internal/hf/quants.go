package hf

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var shardRE = regexp.MustCompile(`(?i)-(\d+)-of-(\d+)\.(gguf|safetensors)$`)

// RequireCompleteShards validates each family within its own directory.
func RequireCompleteShards(paths []string) error {
	type family struct {
		total int
		seen  map[int]bool
	}
	families := map[string]*family{}
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			return fmt.Errorf("duplicate artifact %s", p)
		}
		seen[p] = true
		match := shardRE.FindStringSubmatch(p)
		if match == nil {
			continue
		}
		idx, e1 := strconv.Atoi(match[1])
		total, e2 := strconv.Atoi(match[2])
		if e1 != nil || e2 != nil || idx < 1 || total < 1 || idx > total {
			return fmt.Errorf("invalid shard number in %s", p)
		}
		key := strings.TrimSuffix(p, match[0]) + "." + match[3]
		f := families[key]
		if f == nil {
			f = &family{total: total, seen: map[int]bool{}}
			families[key] = f
		}
		if f.total != total || f.seen[idx] {
			return fmt.Errorf("ambiguous shard family %s", key)
		}
		f.seen[idx] = true
	}
	for key, f := range families {
		if len(f.seen) != f.total {
			return fmt.Errorf("incomplete shard family %s: found %d of %d", key, len(f.seen), f.total)
		}
	}
	return nil
}

type QuantTier struct {
	Name  string
	Files []TreeEntry
	Bytes int64
}

func ListQuantTiers(tree []TreeEntry) []QuantTier {
	byFolder := map[string][]TreeEntry{}
	var root []TreeEntry
	for _, e := range tree {
		if e.Type != "" && e.Type != "file" {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(e.Path), ".gguf") {
			continue
		}
		base := path.Base(e.Path)
		if strings.HasPrefix(strings.ToLower(base), "mmproj") {
			continue
		}
		dir := path.Dir(e.Path)
		if dir == "." {
			root = append(root, e)
			continue
		}
		// Only treat a single top-level folder as a tier.
		if strings.Contains(dir, "/") {
			continue
		}
		byFolder[dir] = append(byFolder[dir], e)
	}

	var tiers []QuantTier
	for name, files := range byFolder {
		tiers = append(tiers, makeTier(name, files))
	}
	if len(root) > 0 {
		// Flat repo: group by quant token in the filename.
		groups := map[string][]TreeEntry{}
		for _, e := range root {
			q := quantFromFilename(path.Base(e.Path))
			if q == "" {
				q = strings.TrimSuffix(path.Base(e.Path), path.Ext(e.Path))
			}
			groups[q] = append(groups[q], e)
		}
		for name, files := range groups {
			tiers = append(tiers, makeTier(name, files))
		}
	}
	sort.Slice(tiers, func(i, j int) bool { return tiers[i].Name < tiers[j].Name })
	return tiers
}

func makeTier(name string, files []TreeEntry) QuantTier {
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	var n int64
	for _, f := range files {
		if f.Bytes() <= 0 || f.Bytes() > math.MaxInt64-n {
			n = 0
			break
		}
		n += f.Bytes()
	}
	return QuantTier{Name: name, Files: files, Bytes: n}
}

func DefaultTier(tiers []QuantTier) (QuantTier, bool) {
	for _, want := range []string{"UD-Q4_K_XL", "Q4_K_M", "UD-Q4_K_M"} {
		if t, ok := FindTier(tiers, want); ok {
			return t, true
		}
	}
	return QuantTier{}, false
}

func FindTier(tiers []QuantTier, name string) (QuantTier, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	var result QuantTier
	for _, t := range tiers {
		if strings.ToLower(t.Name) == want {
			if result.Name != "" {
				return QuantTier{}, false
			}
			result = t
		}
	}
	return result, result.Name != ""
}

func FirstShard(files []TreeEntry) string {
	if len(files) == 0 {
		return ""
	}
	for _, f := range files {
		base := strings.ToLower(path.Base(f.Path))
		if strings.Contains(base, "-00001-of-") {
			return f.Path
		}
	}
	return files[0].Path
}

func quantFromFilename(name string) string {
	upper := strings.ToUpper(name)
	needles := []string{
		"UD-Q8_K_XL", "UD-Q6_K_XL", "UD-Q5_K_XL", "UD-Q4_K_XL", "UD-Q4_K_M",
		"UD-Q3_K_XL", "UD-Q2_K_XL", "UD-IQ4_XS", "UD-IQ3_XXS", "UD-IQ2_XS",
		"Q8_0", "Q6_K", "Q5_K_M", "Q5_K_S", "Q4_K_M", "Q4_K_S", "Q3_K_M", "Q3_K_S",
		"Q2_K", "IQ4_XS", "IQ4_NL", "IQ3_M", "IQ3_XXS", "IQ2_M", "IQ2_XS", "IQ2_XXS",
		"BF16", "F16", "F32",
	}
	for _, n := range needles {
		if i := strings.Index(upper, n); i >= 0 && (i == 0 || strings.ContainsRune("-_. ", rune(upper[i-1]))) && (i+len(n) == len(upper) || strings.ContainsRune("-. ", rune(upper[i+len(n)]))) {
			return n
		}
	}
	return ""
}
