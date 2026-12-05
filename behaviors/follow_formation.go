package behaviors

import _ "embed"

//go:embed follow-formation.lua
var followFormationSource string

// FollowFormationSource composes the same class/profession policies as the host.
var FollowFormationSource = ClassPolicySource + ProfessionPolicySource + followFormationSource
