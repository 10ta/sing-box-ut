package badversion

import (
	"strconv"
	"strings"
)

// NewerBuildUT reports whether left is a later sing-box-ut build of the same
// upstream version as right: 1.15.0-beta.4-ut.28 after 1.15.0-beta.4-ut.27.
// Parse drops the -ut suffix, so to GreaterThan the two are equal and no
// update check ever offers the second one.
func NewerBuildUT(left string, right string) bool {
	leftBase, leftBuild := splitBuildUT(left)
	rightBase, rightBuild := splitBuildUT(right)
	return leftBase == rightBase && leftBuild > rightBuild
}

// splitBuildUT splits off N of -ut.N; -ut is build 1, upstream's own is 0.
func splitBuildUT(version string) (base string, build int) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	base, suffix, found := strings.Cut(version, "-ut")
	if !found {
		return base, 0
	}
	if suffix == "" {
		return base, 1
	}
	build, err := strconv.Atoi(strings.TrimPrefix(suffix, "."))
	if err != nil {
		return version, 0
	}
	return base, build
}
