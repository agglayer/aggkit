package migrations

import (
	_ "embed"

	"github.com/agglayer/aggkit/aggkit/db"
	"github.com/agglayer/aggkit/aggkit/db/types"
)

//go:embed l2gersync0001.sql
var mig001 string

//go:embed l2gersync0002.sql
var mig002 string

//go:embed l2gersync0003.sql
var mig003 string

//go:embed l2gersync0004.sql
var mig004 string

//go:embed l2gersync0005.sql
var mig005 string

//go:embed l2gersync0006.sql
var mig006 string

var migrationsL2gersync []types.Migration = []types.Migration{
	{
		ID:  "l2gersync0001",
		SQL: mig001,
	},
	{
		ID:  "l2gersync0002",
		SQL: mig002,
	},
	{
		ID:  "l2gersync0003",
		SQL: mig003,
	},
	{
		ID:  "l2gersync0004",
		SQL: mig004,
	},
	{
		ID:  "l2gersync0005",
		SQL: mig005,
	},
	{
		ID:  "l2gersync0006",
		SQL: mig006,
	},
}

func RunMigrations(dbPath string) error {
	return RunMigrationsWithList(dbPath, migrationsL2gersync)
}

func RunMigrationsWithList(dbPath string, migrations []types.Migration) error {
	originMigrations := make([]types.Migration, len(migrations))
	copy(originMigrations, migrations)
	return db.RunMigrations(dbPath, originMigrations)
}

func RunMigrationsDown(dbPath string, migrations []types.Migration, maxMigrations int) error {
	originMigrations := make([]types.Migration, len(migrations))
	copy(originMigrations, migrations)
	return db.RunMigrationsDown(dbPath, originMigrations, nil, maxMigrations)
}
