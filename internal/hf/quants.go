package hf

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var shardRE = regexp.MustCompile(`(?i)-(\d+)-of-(\d+)\.gguf$`)

func RequireCompleteShards(paths []string) error {
	type fam struct {
		total int
		seen  map[int]bool
	}
	fams := map[string]*fam{}
	for _, p := range paths {
		base := path.Base(p)
		m := shardRE.FindStringSubmatch(base)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[1])
		total, _ := strconv.Atoi(m[2])
		if total <= 1 {
			continue
		}
		key := shardRE.ReplaceAllString(base, "")
		f := fams[key]
		if f == nil {
			f = &fam{total: total, seen: map[int]bool{}}
			fams[key] = f
		}
		if f.total != total {
			return fmt.Errorf("inconsistent GGUF shard count for %s", base)
		}
		f.seen[idx] = true
	}
	for key, f := range fams {
		for i := 1; i <= f.total; i++ {
			if !f.seen[i] {
				return fmt.Errorf("incomplete GGUF shard set %s: missing %05d of %05d", key, i, f.total)
			}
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
	if len(tiers) == 0 {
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
	for _, t := range tiers {
		if strings.ToLower(t.Name) == want {
			return t, true
		}
	}
	return QuantTier{}, false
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
		if strings.Contains(upper, n) {
			return n
		}
	}
	return ""
}
