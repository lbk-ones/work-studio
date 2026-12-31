package studio

import (
	"reflect"
	"time"
)

// A mapping carries field names, not ordinals or SQL supplied by the caller.
// Unmapped fields are omitted so target defaults retain their normal behavior.
type DatabaseMigrationField struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type DatabaseMigrationRequest struct {
	Source          DatabaseRowTable         `json:"source"`
	Target          DatabaseRowTable         `json:"target"`
	SourceProfileID string                   `json:"sourceProfileId"`
	TargetProfileID string                   `json:"targetProfileId"`
	Mapping         []DatabaseMigrationField `json:"mapping"`
	Mode            string                   `json:"mode"`
	BatchSize       int                      `json:"batchSize"`
	Token           string                   `json:"token"`
	Confirmed       bool                     `json:"confirmed"`
	ConfirmTable    string                   `json:"confirmTable"`
}

type DatabaseMigrationPreview struct {
	Token      string      `json:"token"`
	Columns    []string    `json:"columns"`
	Rows       [][]*string `json:"rows"`
	Clipped    bool        `json:"clipped"`
	More       bool        `json:"more"`
	Warnings   []string    `json:"warnings"`
	Production bool        `json:"production"`
	TargetName string      `json:"targetName"`
	BatchSize  int         `json:"batchSize"`
}

type DatabaseMigrationProgress struct {
	SessionID    string `json:"sessionId"`
	Status       string `json:"status"`
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	Outcome      string `json:"outcome"`
	Rows         int64  `json:"rows"`
	Committed    int64  `json:"committed"`
	ElapsedMS    int64  `json:"elapsedMs"`
	TargetClosed bool   `json:"targetClosed"`
}

// Frozen at inspection open. Neither the saved target nor the route can be
// substituted while changing from the inspection to the private writer.
type databaseInspectionProfile struct {
	profile DatabaseProfile
	binding string
}

func (inspected *databaseInspectionProfile) matches(profile DatabaseProfile, binding string) bool {
	return inspected != nil && inspected.binding == binding && reflect.DeepEqual(inspected.profile, profile)
}

type databaseMigrationGrant struct {
	token, plan, sample string
	expires             time.Time
}
