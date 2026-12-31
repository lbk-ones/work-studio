package studio

import (
	"errors"
	"fmt"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

type databaseImportValidator struct {
	index       int
	col         p.DBColumn
	rejectEmpty bool
	check       func(p.DBColumn, string) error
}

type databaseImportValidators []databaseImportValidator

// Build once from the live target metadata. Mapping indexes refer to file
// fields, so skipped and reordered fields do not shift the validation rules.
func databaseImportChecks(engine string, columns []p.DBColumn, mapping []string) databaseImportValidators {
	gauss := engine == "opengauss" || engine == "gaussdb"
	yashan := engine == "yashandb"
	switch engine {
	case "opengauss", "gaussdb", "dm", "yashandb", "h2", "postgresql", "highgo", "mysql":
	default:
		return nil
	}
	known := make(map[string]databaseImportValidator)
	for _, col := range columns {
		var check func(p.DBColumn, string) error
		unsigned := engine == "mysql" && col.JDBCType == 3 && strings.EqualFold(strings.TrimSpace(col.Type), "DECIMAL UNSIGNED")
		// DATE retains a clock, but never fractions. mapDateToTimestamp
		// can make the driver report it as JDBC TIMESTAMP with no scale.
		if yashan && strings.EqualFold(strings.TrimSpace(col.Type), "DATE") {
			col.JDBCType, col.Scale = 93, new(0)
		}
		switch col.JDBCType {
		case 2, 3:
			if unsigned {
				if !boundedImportDecimal(engine, col) {
					col.Scale = nil // Check only the sign on an older Agent.
				}
				check = validateUnsignedImportDecimal
			} else if boundedImportDecimal(engine, col) {
				check = validateDatabaseImportDecimal
			}
		case 92, 93, 2013, 2014:
			if col.Scale != nil && (gauss || engine == "dm" || yashan || knownImportTimeScale(engine, col)) {
				check = validateDatabaseImportScale
			}
		}
		if gauss {
			switch strings.ToUpper(strings.TrimSpace(col.Type)) {
			case "BIT", "VARBIT", "BIT VARYING":
				check = validateGaussImportBits
			case "DATEA":
				// GaussDB DATEA has its own parser for era suffixes.
				check = nil
			}
		}
		if check != nil || yashan {
			known[col.Name] = databaseImportValidator{col: col, check: check, rejectEmpty: yashan}
		}
	}
	var checks databaseImportValidators
	for i, name := range mapping {
		if v, ok := known[name]; ok && name != "" {
			v.index = i
			checks = append(checks, v)
		}
	}
	return checks
}

// Match the table metadata used by gridEdit.ts. Unbounded NUMERIC, unknown
// scales, floats, vendor aliases and sentinel column widths are not evidence
// of a declared precision. Do not infer a scale from the displayed value.
func boundedImportDecimal(engine string, col p.DBColumn) bool {
	if col.Scale == nil || col.Size < 1 || *col.Scale < 0 || *col.Scale > col.Size {
		return false
	}
	typ := strings.ToUpper(strings.TrimSpace(col.Type))
	switch engine {
	case "h2":
		return col.Size <= 100000 && (col.JDBCType == 2 && typ == "NUMERIC" || col.JDBCType == 3 && typ == "DECIMAL")
	case "postgresql", "highgo":
		return col.JDBCType == 2 && typ == "NUMERIC" && col.Size <= 1000
	case "mysql":
		return col.JDBCType == 3 && (typ == "DECIMAL" || typ == "DECIMAL UNSIGNED") && col.Size <= 65 && *col.Scale <= 30
	case "yashandb":
		return col.JDBCType == 2 && typ == "NUMBER" && col.Size <= 38
	}
	return false
}

func knownImportTimeScale(engine string, col p.DBColumn) bool {
	if col.Scale == nil || *col.Scale < 0 || *col.Scale > 9 || (engine != "h2" && *col.Scale > 6) {
		return false
	}
	typ := strings.ToUpper(strings.TrimSpace(col.Type))
	if col.JDBCType == 92 && typ == "TIME" || col.JDBCType == 93 && typ == "TIMESTAMP" {
		return true
	}
	switch engine {
	case "h2":
		return col.JDBCType == 2013 && typ == "TIME WITH TIME ZONE" || col.JDBCType == 2014 && typ == "TIMESTAMP WITH TIME ZONE"
	case "postgresql", "highgo":
		return col.JDBCType == 92 && typ == "TIMETZ" || col.JDBCType == 93 && typ == "TIMESTAMPTZ"
	case "mysql":
		return col.JDBCType == 93 && typ == "DATETIME"
	}
	return false
}

func validateUnsignedImportDecimal(col p.DBColumn, value string) error {
	return validateImportDecimal(col, value, true)
}

func validateDatabaseImportDecimal(col p.DBColumn, value string) error {
	return validateImportDecimal(col, value, false)
}

// Compare the first and last nonzero digits with the column's decimal
// window. Parsing only the exponent avoids floating point conversion and
// avoids expanding long scientific notation into a huge decimal string.
func validateImportDecimal(col p.DBColumn, value string, unsigned bool) error {
	negative := strings.HasPrefix(value, "-")
	if negative || strings.HasPrefix(value, "+") {
		value = value[1:]
	}
	point, first, end, digits, exponent := -1, -1, 0, 0, 0
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == 'e' || ch == 'E' {
			exp := value[i+1:]
			negativeExponent := strings.HasPrefix(exp, "-")
			if negativeExponent || strings.HasPrefix(exp, "+") {
				exp = exp[1:]
			}
			if exp == "" {
				return errors.New("请输入有效数值")
			}
			for j := 0; j < len(exp); j++ {
				if exp[j] < '0' || exp[j] > '9' {
					return errors.New("请输入有效数值")
				}
				// A larger shift can never fit, regardless of leading zeros.
				if exponent <= len(value)+col.Size {
					exponent = exponent*10 + int(exp[j]-'0')
				}
			}
			if negativeExponent {
				exponent = -exponent
			}
			break
		}
		if ch == '.' && point < 0 {
			point = digits
			continue
		}
		if ch < '0' || ch > '9' {
			// PostgreSQL handles special NUMERIC values without BigDecimal.
			if !unsigned && (strings.EqualFold(value, "NaN") || strings.EqualFold(value, "Infinity")) {
				return nil
			}
			return errors.New("请输入有效数值")
		}
		if ch != '0' {
			if first < 0 {
				first = digits
			}
			end = digits + 1
		}
		digits++
	}
	if digits == 0 {
		return errors.New("请输入有效数值")
	}
	if first < 0 { // All spellings of zero, including -0.00.
		return nil
	}
	if unsigned && negative {
		return errors.New("无符号小数不能为负数")
	}
	if col.Scale == nil {
		return nil
	}
	if point < 0 {
		point = digits
	}
	scale := *col.Scale
	// Keep the untrusted exponent on its own side of each comparison.
	if exponent < end-point-scale || exponent > first-point+col.Size-scale {
		return fmt.Errorf("数值超出目标精度 (%d, %d)，请调整精度或数值", col.Size, scale)
	}
	return nil
}

// Some servers round excess fractional seconds during a successful insert.
// Check all rows, allowing extra trailing zeroes. The JDBC binder remains
// responsible for date, time and offset syntax.
func validateDatabaseImportScale(col p.DBColumn, value string) error {
	switch col.JDBCType {
	case 92, 93, 2013, 2014: // TIME, TIMESTAMP and their offset variants
	default:
		return nil
	}
	if col.Scale == nil || *col.Scale < 0 || *col.Scale >= 9 {
		return nil
	}
	_, part, fractional := strings.Cut(value, ".")
	if !fractional {
		return nil
	}
	for i := 0; i < len(part) && part[i] >= '0' && part[i] <= '9'; i++ {
		if i >= *col.Scale && part[i] != '0' {
			return fmt.Errorf("时间小数超过目标列的 %d 位精度", *col.Scale)
		}
	}
	return nil
}

func (checks databaseImportValidators) validate(row []*string, number int64) error {
	for _, v := range checks {
		value := row[v.index]
		if value == nil {
			continue
		}
		if v.rejectEmpty && *value == "" {
			return fmt.Errorf("数据第 %d 行，列 %.128q: 崖山默认模式会将空字符串转换为 NULL，请明确使用 NULL 或填写值", number, v.col.Name)
		}
		if v.check != nil {
			if err := v.check(v.col, *value); err != nil {
				return fmt.Errorf("数据第 %d 行，列 %.128q: %w", number, v.col.Name, err)
			}
		}
	}
	return nil
}

// Dolphin can silently pad or truncate a bit string during assignment. The
// JDBC bind only carries the base type, so check the declared width here.
func validateGaussImportBits(col p.DBColumn, value string) error {
	if len(strings.Trim(value, "01")) != 0 {
		return errors.New("位串只能包含 0 和 1")
	}
	if col.Size > 0 {
		if strings.EqualFold(strings.TrimSpace(col.Type), "BIT") {
			if len(value) != col.Size {
				return fmt.Errorf("BIT(%d) 必须恰好包含 %d 位", col.Size, col.Size)
			}
		} else if len(value) > col.Size {
			return fmt.Errorf("变长位串最多允许 %d 位", col.Size)
		}
	}
	return nil
}
