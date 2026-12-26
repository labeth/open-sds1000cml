//go:build !race

// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

// raceBuild: the race build makes the memory a buffer grows by twice, so the
// figures of what a reply takes do not hold in it.
const raceBuild = false
