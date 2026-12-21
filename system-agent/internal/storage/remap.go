package storage

import "strings"

// Under reports whether path is root itself or inside it ("/mnt/a" is not under "/mnt/ab").
func Under(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// pathChar reports characters that continue a path name: a root found right after or
// before one of them is part of a longer path ("/x/mnt/a", "/mnt/ab").
func pathChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._-+@~%/", c) >= 0
}

// ReplaceRoot rewrites every path in text that is root or lies under it, so that it lies
// under newRoot instead: "/mnt/a/x" → "/mnt/b/x", "/mnt/a" → "/mnt/b". It works on any text
// (YAML, .env, XML, JSON) because it only matches whole path names. It returns the new
// text and how many paths changed.
func ReplaceRoot(text, root, newRoot string) (string, int) {
	if root == "" || root == newRoot {
		return text, 0
	}
	var b strings.Builder
	n, i := 0, 0
	for {
		j := strings.Index(text[i:], root)
		if j < 0 {
			break
		}
		j += i
		end := j + len(root)
		startOK := j == 0 || !pathChar(text[j-1])
		endOK := end == len(text) || text[end] == '/' || !pathChar(text[end])
		if startOK && endOK {
			b.WriteString(text[i:j])
			b.WriteString(newRoot)
			n++
		} else {
			b.WriteString(text[i:end])
		}
		i = end
	}
	if n == 0 {
		return text, 0
	}
	b.WriteString(text[i:])
	return b.String(), n
}
