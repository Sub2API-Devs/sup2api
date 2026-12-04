package converters

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/gormtest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The SQL snapshots of the statements on protocol_converter_choices (see
// package gormtest).

func TestSQLChoiceRows(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return choiceRows(db).Find(&[]model.ProtocolConverterChoice{}) })
}

func TestSQLChoiceRow(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB {
		return choiceRow(db, "openai.chat").Take(&model.ProtocolConverterChoice{})
	})
}

func TestSQLUpsertChoice(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB {
		return upsertChoice(db, &model.ProtocolConverterChoice{Protocol: "openai.chat", Side: "inbound", ProviderPluginKey: "acme", Owner: "core", ChosenBy: 7})
	})
}

func TestSQLProviderOf(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return providerOf(db, "acme", "").Take(&providerRow{}) })
}

func TestSQLProviders(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return providers(db).Find(&[]staleRow{}) })
}

func TestSQLProviderPlugins(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return providerPlugins(db).Find(&[]pluginRow{}) })
}

func TestSQLPendingVersions(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return pendingVersions(db).Find(&[]pendingRow{}) })
}

func TestSQLChosenBy(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB { return chosenBy(db).Find(&[]choiceRowView{}) })
}

func TestSQLEventRows(t *testing.T) {
	gormtest.Assert(t, func(db *gorm.DB) *gorm.DB {
		return eventRows(db, "openai.chat", time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)).Find(&[]model.AuditLog{})
	})
}
