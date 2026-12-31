package dbdrivers

import (
	"strings"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

// ValidViewSources is shared by the pool and its physical JDBC worker. The
// action always binds two identifiers to a fixed, read-only catalog query.
func ValidViewSources(engine string, q p.DBRequest) bool {
	valid := func(name string) bool {
		return name != "" && len(name) <= 256 && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
	}
	return engine == "mysql" && q.Action == "viewSources" && q.ObjectType == "VIEW" &&
		valid(q.Catalog) && valid(q.Table) && q.Schema == "" && q.SQL == "" && q.Search == "" && q.Cursor == "" &&
		q.OwnerTable == "" && q.SpecificName == "" && q.WorkerID == "" && q.LastActive == 0 &&
		len(q.Params)+len(q.ParamTypes)+len(q.Edits)+len(q.Batch) == 0 &&
		!q.ExplainJSON && !q.Sticky && !q.ExpectTransaction && q.Limit == 0 && q.Offset == 0 &&
		(q.Lane == "" || q.Lane == "meta")
}
