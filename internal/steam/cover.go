package steam

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

const maxNestedCoverDepth = 2

var supportedCoverExtensions = map[string]int{
	".jpg":  0,
	".jpeg": 1,
	".png":  2,
	".webp": 3,
}

var portraitCoverPrefixes = []string{
	"library_600x900",
	"library_capsule",
}

type portraitCoverCandidate struct {
	path          string
	familyRank    int
	languageRank  int
	extensionRank int
	depth         int
	name          string
}

func (s *DiscoveryService) findLocalCover(appID, root string) string {
	cacheRoot := filepath.Join(root, "appcache", "librarycache")
	appCacheDir := filepath.Join(cacheRoot, appID)
	if cover := s.findCoverInDirectory(appCacheDir, "library_600x900"); cover != "" {
		return cover
	}
	if cover := s.findNestedPortraitCover(appCacheDir, maxNestedCoverDepth); cover != "" {
		return cover
	}
	return s.findCoverInDirectory(cacheRoot, appID+"_library_600x900")
}

func (s *DiscoveryService) findNestedPortraitCover(directory string, maxDepth int) string {
	covers := make([]portraitCoverCandidate, 0)
	var scan func(string, int)
	scan = func(current string, depth int) {
		entries, err := s.readDir(current)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.Type()&fs.ModeSymlink != 0 {
				continue
			}
			path := filepath.Join(current, entry.Name())
			if entry.IsDir() {
				if depth < maxDepth {
					scan(path, depth+1)
				}
				continue
			}
			info, infoErr := entry.Info()
			if infoErr != nil || !info.Mode().IsRegular() {
				continue
			}
			name := strings.ToLower(entry.Name())
			extension := strings.ToLower(filepath.Ext(name))
			extensionRank, supported := supportedCoverExtensions[extension]
			if !supported {
				continue
			}
			stem := strings.TrimSuffix(name, extension)
			for familyRank, prefix := range portraitCoverPrefixes {
				languageRank, matches := coverLanguageRank(stem, prefix)
				if !matches {
					continue
				}
				covers = append(covers, portraitCoverCandidate{
					path:          path,
					familyRank:    familyRank,
					languageRank:  languageRank,
					extensionRank: extensionRank,
					depth:         depth,
					name:          strings.ToLower(filepath.ToSlash(path)),
				})
				break
			}
		}
	}

	scan(directory, 0)
	sort.Slice(covers, func(i, j int) bool {
		if covers[i].familyRank != covers[j].familyRank {
			return covers[i].familyRank < covers[j].familyRank
		}
		if covers[i].languageRank != covers[j].languageRank {
			return covers[i].languageRank < covers[j].languageRank
		}
		if covers[i].extensionRank != covers[j].extensionRank {
			return covers[i].extensionRank < covers[j].extensionRank
		}
		if covers[i].depth != covers[j].depth {
			return covers[i].depth < covers[j].depth
		}
		return covers[i].name < covers[j].name
	})
	if len(covers) == 0 {
		return ""
	}
	return covers[0].path
}

func (s *DiscoveryService) findCoverInDirectory(directory, prefix string) string {
	entries, err := s.readDir(directory)
	if err != nil {
		return ""
	}
	type rankedCover struct {
		path          string
		languageRank  int
		extensionRank int
		name          string
	}
	covers := make([]rankedCover, 0)
	prefix = strings.ToLower(prefix)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		name := strings.ToLower(entry.Name())
		extension := strings.ToLower(filepath.Ext(name))
		extensionRank, supported := supportedCoverExtensions[extension]
		if !supported {
			continue
		}
		stem := strings.TrimSuffix(name, extension)
		languageRank, matches := coverLanguageRank(stem, prefix)
		if !matches {
			continue
		}
		covers = append(covers, rankedCover{
			path:          filepath.Join(directory, entry.Name()),
			languageRank:  languageRank,
			extensionRank: extensionRank,
			name:          name,
		})
	}
	sort.Slice(covers, func(i, j int) bool {
		if covers[i].languageRank != covers[j].languageRank {
			return covers[i].languageRank < covers[j].languageRank
		}
		if covers[i].extensionRank != covers[j].extensionRank {
			return covers[i].extensionRank < covers[j].extensionRank
		}
		return covers[i].name < covers[j].name
	})
	if len(covers) == 0 {
		return ""
	}
	return covers[0].path
}

func coverLanguageRank(stem, prefix string) (int, bool) {
	switch stem {
	case prefix + "_schinese":
		return 0, true
	case prefix:
		return 1, true
	case prefix + "_tchinese":
		return 2, true
	default:
		return 3, strings.HasPrefix(stem, prefix+"_")
	}
}
