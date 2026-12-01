package app

import (
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/database"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// experimentalEngineWarning is logged at startup when the server runs on
// postgres
const experimentalEngineWarning = "PostgreSQL support is experimental"

// SetupDatabase sets up the database
// this includes creating the database connection
func SetupDatabase(
	conf *config.Config,
) (*gorm.DB, error) {
	// create db connection
	return database.FromConfig(*conf)
}

// warnExperimentalEngine logs a warning when the config runs on postgres.
// sqlite logs nothing.
func warnExperimentalEngine(logger *zap.SugaredLogger, conf *config.Config) {
	if conf.Database().Engine == config.DatabaseEnginePostgres {
		logger.Warn(experimentalEngineWarning)
	}
}
