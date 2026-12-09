package guest

import (
	"encoding/json"
	"time"
)

// Limits are the per-group quotas (设计「限额」). A zero field in a request means "the default";
// a group can only be opened with limits at or below the defaults.
type Limits struct {
	MaxMembers         int   `json:"max_members"`
	PerMinute          int   `json:"per_minute"`            // messages per member per minute
	MaxBody            int   `json:"max_body"`              // bytes of one message
	MaxMsgsPerMember   int   `json:"max_msgs_member"`       // stored messages per member
	MaxBodyPerMember   int64 `json:"max_body_member"`       // body bytes per member
	MaxBodyPerGroup    int64 `json:"max_body_group"`        // body bytes per group
	MaxFile            int64 `json:"max_file"`              // bytes of one file
	MaxFilesPerMember  int64 `json:"max_files_member"`      // file bytes per member
	MaxFilesPerGroup   int64 `json:"max_files_group"`       // file bytes per group
	PollsPerMember     int   `json:"polls_member"`          // concurrent long polls per member
	SocketsPerMember   int   `json:"sockets_member"`        // concurrent websockets per member
	JoinsPerMinute     int   `json:"joins_minute"`          // join attempts per group / per source address
	OwnerPollsPerGroup int   `json:"owner_polls_per_group"` // concurrent owner-side polls per caller per group
}

// DefaultLimits is the design's table.
var DefaultLimits = Limits{
	MaxMembers: 10, PerMinute: 30, MaxBody: 64 << 10,
	MaxMsgsPerMember: 2000, MaxBodyPerMember: 20 << 20, MaxBodyPerGroup: 100 << 20,
	MaxFile: 1 << 20, MaxFilesPerMember: 10 << 20, MaxFilesPerGroup: 20 << 20,
	PollsPerMember: 2, SocketsPerMember: 1, JoinsPerMinute: 10, OwnerPollsPerGroup: 4,
}

// Lifetime numbers.
const (
	DefaultTTL = 24 * time.Hour
	MaxTTL     = 7 * 24 * time.Hour
	// MaxWait is the longest long poll.
	MaxWait = 50 * time.Second
	// OrphanFileAge is how long an uploaded file may stay unattached to a message.
	OrphanFileAge = time.Hour
	// UnreachableNoticeEvery is the minimum gap between two "session ended" notices of one group.
	UnreachableNoticeEvery = time.Hour
	// ViewTicketTTL is how long a view ticket can be redeemed.
	ViewTicketTTL = 60 * time.Second
)

func minPos[T int | int64](def, req T) T {
	if req > 0 && req < def {
		return req
	}
	return def
}

// Clamp resolves a requested Limits against the defaults: unset fields take the default, and a
// field above the default is lowered to it (a group can only be opened with smaller limits).
func (l Limits) Clamp() Limits {
	d := DefaultLimits
	return Limits{
		MaxMembers: minPos(d.MaxMembers, l.MaxMembers), PerMinute: minPos(d.PerMinute, l.PerMinute),
		MaxBody: minPos(d.MaxBody, l.MaxBody), MaxMsgsPerMember: minPos(d.MaxMsgsPerMember, l.MaxMsgsPerMember),
		MaxBodyPerMember: minPos(d.MaxBodyPerMember, l.MaxBodyPerMember), MaxBodyPerGroup: minPos(d.MaxBodyPerGroup, l.MaxBodyPerGroup),
		MaxFile: minPos(d.MaxFile, l.MaxFile), MaxFilesPerMember: minPos(d.MaxFilesPerMember, l.MaxFilesPerMember),
		MaxFilesPerGroup: minPos(d.MaxFilesPerGroup, l.MaxFilesPerGroup),
		PollsPerMember:   minPos(d.PollsPerMember, l.PollsPerMember), SocketsPerMember: minPos(d.SocketsPerMember, l.SocketsPerMember),
		JoinsPerMinute: minPos(d.JoinsPerMinute, l.JoinsPerMinute), OwnerPollsPerGroup: minPos(d.OwnerPollsPerGroup, l.OwnerPollsPerGroup),
	}
}

func (l Limits) json() string {
	b, _ := json.Marshal(l)
	return string(b)
}

func parseLimits(s string) Limits {
	var l Limits
	if s != "" {
		_ = json.Unmarshal([]byte(s), &l)
	}
	return l.Clamp()
}
