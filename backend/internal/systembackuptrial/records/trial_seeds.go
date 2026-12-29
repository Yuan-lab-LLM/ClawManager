package records

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
)

// The trial keeps deployment-owned defaults already present on a fresh
// migrated target. A scoped Gateway restore requires empty gateway tables.
func trialSeedLimit(name string) int {
	switch name {
	case "system_image_settings", "skill_hub_tags", "llm_models", "llm_runtime_model_aliases", "llm_runtime_provider_refs":
		return 128
	case "instance_lifecycle_scheduler", "northbound_admin_settings":
		return 1
	default:
		return 0
	}
}

func validTrialSeedRow(table string, row Row) bool {
	switch table {
	case "instance_lifecycle_scheduler":
		return row["id"].String() == "1" && row["revision"].String() == "0"
	case "northbound_admin_settings":
		return row["id"].String() == "1" && row["version"].String() == "1" &&
			row["updated_by"].Null && row["external_node_port"].String() == "0"
	default:
		return true
	}
}

func captureTrialSeeds(ctx context.Context, q queryer, catalog []Table, teams bool, content TrialCatalogContent) (map[string][32]byte, error) {
	result := make(map[string][32]byte)
	for _, table := range catalog {
		if trialSeedLimit(table.Name) == 0 || (strings.HasPrefix(table.Name, "llm_") && (!teams || content.AIGateway)) ||
			(content.SkillHub && table.Name == "skill_hub_tags") ||
			(content.Resources && table.Name == "system_image_settings") ||
			(content.SiteSettings && table.Name == "northbound_admin_settings") {
			continue
		}
		digest, err := trialSeedDigest(ctx, q, table)
		if err != nil {
			return nil, err
		}
		result[table.Name] = digest
	}
	return result, nil
}

// Fingerprint the reviewed target defaults in the restore transaction and
// compare them independently by primary key after commit. The rows themselves
// never appear in the backup, task metadata or restoration plan.
func trialSeedDigest(ctx context.Context, q queryer, table Table) ([32]byte, error) {
	var digest [32]byte
	rowLimit := trialSeedLimit(table.Name)
	keysInOrder := []string{"id"}
	switch table.Name {
	case "llm_runtime_model_aliases":
		keysInOrder = []string{"alias"}
	case "llm_runtime_provider_refs":
		keysInOrder = []string{"provider_id", "model_ref"}
	}
	if rowLimit == 0 || table.Engine != "InnoDB" || !slices.Equal(table.PrimaryKey, keysInOrder) || len(table.Columns) == 0 {
		return digest, ErrSchema
	}
	name, err := quoted(table.Name)
	if err != nil {
		return digest, err
	}
	var cols []string
	for _, column := range table.Columns {
		col, err := quoted(column.Name)
		if err != nil {
			return digest, err
		}
		cols = append(cols, col)
	}
	var keys []string
	for _, key := range table.PrimaryKey {
		column, err := quoted(key)
		if err != nil {
			return digest, err
		}
		keys = append(keys, column)
	}
	rows, err := q.QueryContext(ctx, "SELECT "+strings.Join(cols, ",")+" FROM "+name+" ORDER BY "+strings.Join(keys, ","))
	if err != nil {
		return digest, ErrDatabase
	}
	defer rows.Close()
	h := sha256.New()
	h.Write([]byte(SchemaDigest(table)))
	encoder := json.NewEncoder(h)
	scan := newCaptureScanSlots(len(cols))
	var count, size int
	for rows.Next() {
		count++
		if count > rowLimit {
			return digest, ErrNotEmpty
		}
		values, err := scan.scan(ctx, rows)
		if err != nil {
			return digest, ErrDatabase
		}
		row := make(Row, len(cols))
		for i, value := range values {
			cell, err := rawCell(value)
			if err != nil {
				return digest, err
			}
			size += len(cell.Bytes)
			if size > 256<<10 {
				return digest, ErrCapacity
			}
			row[table.Columns[i].Name] = cell
		}
		if !validTrialSeedRow(table.Name, row) {
			return digest, ErrNotEmpty
		}
		if err := encoder.Encode(row); err != nil {
			return digest, ErrData
		}
		clear(values)
	}
	if rows.Err() != nil {
		return digest, ErrDatabase
	}
	copy(digest[:], h.Sum(nil))
	return digest, nil
}
