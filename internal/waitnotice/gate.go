package waitnotice

// GateGraceSec is how long a turn must have been open before it counts as "waiting for me": a
// turn that lasts less than this is usually answered at the keyboard before the person ever
// looks at the list.
const GateGraceSec = 300

// GateRipe reports whether a turn that ended (asked) at askedAt has waited out the grace
// period at now. When it has not, recheckAt is the unix second it will, so a client can
// refetch exactly then.
func GateRipe(now, askedAt int64) (ripe bool, recheckAt int64) {
	at := askedAt + GateGraceSec
	if now < at {
		return false, at
	}
	return true, 0
}
