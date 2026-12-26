//go:build !race

// ENGMODEL-OWNER-UNIT: FU-APP-APP

package app

// raceBuild: the race build makes the memory a buffer grows by twice, so the
// bytes allocated say nothing in it, and a capture takes it a fifth of a second,
// so neither do the pictures shown in a given time.
const raceBuild = false
