// Package contracttest checks that the claim this runner sends is one the prod
// Echopoint API accepts. It is its own module so that its validator,
// kin-openapi, stays out of the runner's go.mod: every module that imports the
// runner (Echopoint, the CLI) would otherwise inherit that version through
// minimal version selection.
package contracttest
