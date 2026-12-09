package cohortsql

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// SchemaIdentity computes the canonical schema fingerprint (type:name lines)
// and a full sqlite_master name+SQL hash from the actual database.
func SchemaIdentity(db *sql.DB) (string, string, error) {
	rows, err := db.Query(`SELECT type, name FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		return "", "", err
	}
	fp := sha256.New()
	for rows.Next() {
		var typ, name string
		if err := rows.Scan(&typ, &name); err != nil {
			rows.Close()
			return "", "", err
		}
		fmt.Fprintf(fp, "%s:%s\n", typ, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", "", err
	}
	rows.Close()

	tables, err := db.Query(`SELECT name, coalesce(sql,'') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return "", "", err
	}
	full := sha256.New()
	for tables.Next() {
		var name, sqlText string
		if err := tables.Scan(&name, &sqlText); err != nil {
			tables.Close()
			return "", "", err
		}
		fmt.Fprintf(full, "%s\n%s\n", name, sqlText)
	}
	if err := tables.Err(); err != nil {
		tables.Close()
		return "", "", err
	}
	tables.Close()
	return hex.EncodeToString(fp.Sum(nil)), hex.EncodeToString(full.Sum(nil)), nil
}
