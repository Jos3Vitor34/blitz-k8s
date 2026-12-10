package data

import _ "embed"

// TeamsJSON contains the embedded baseline NFL teams and Elo ratings dataset.
//
//go:embed teams.json
var TeamsJSON []byte
