// Package model describes the tables of modelcheck as GORM models: the one
// description of them. migrations/*.sql stay what the host runs;
// `sub2api-plugin db check` (run by pack) fails while the two disagree.
package model

import (
	"encoding/json"
	"time"
)

// All lists every model, for sub2api-plugin db.
func All() []any {
	return []any{&Config{}, &Result{}, &Run{}}
}

// Prefix starts the name of every table, index and constraint of the
// plugin: they live in the core's schema (manifest.TablePrefix, CONTRACTS §130).
const Prefix = "plg_modelcheck__"

// ConfigID is the id of the one configuration row.
const ConfigID = 1

// Config holds the configuration document (rules.Config), one row.
type Config struct {
	ID        int16           `gorm:"primaryKey;autoIncrement:false;default:1;check:plg_modelcheck__configs_id_check,id = 1"`
	Version   int64           `gorm:"not null;default:1"`
	Config    json.RawMessage `gorm:"type:jsonb;not null"`
	UpdatedAt time.Time       `gorm:"not null;default:now();autoUpdateTime:false"`
}

func (Config) TableName() string { return Prefix + "configs" }

// Result states.
const (
	StateMatched    = "matched"
	StateMismatched = "mismatched"
	// StateInsufficient: no round had enough valid answers for a
	// calibrated probability; nothing is judged (no disable, no clear).
	StateInsufficient = "insufficient"
	// StateLowConfidence: calibrated rounds, but no majority of the rounds
	// had a top candidate of at least 75%; nothing is judged either.
	StateLowConfidence = "low_confidence"
	StateRunning       = "running"
	StateError         = "error"
)

// Result is the latest verification of an (account, model).
type Result struct {
	AccountID         int64           `gorm:"primaryKey;autoIncrement:false"`
	Model             string          `gorm:"primaryKey"`
	Verifier          string          `gorm:"not null"`
	Protocol          string          `gorm:"not null;default:''"`
	State             string          `gorm:"not null;index:plg_modelcheck__results_state_idx"`
	TopModel          string          `gorm:"not null;default:''"`
	TopProbability    float64         `gorm:"type:double precision;not null;default:0"`
	ProbabilityStatus string          `gorm:"not null;default:''"`
	TopCandidates     json.RawMessage `gorm:"type:jsonb;not null;default:'[]'::jsonb"`
	RoundsCompleted   int             `gorm:"type:integer;not null;default:0"`
	// ValidSamples is the most valid answers of one round (of 3).
	ValidSamples int `gorm:"type:integer;not null;default:0"`
	// RoundsPlanned is how many rounds ran, VotesMatched and
	// VotesMismatched how many of them judged so.
	RoundsPlanned   int `gorm:"type:integer;not null;default:0"`
	VotesMatched    int `gorm:"type:integer;not null;default:0"`
	VotesMismatched int `gorm:"type:integer;not null;default:0"`
	// MismatchModel is the model the mismatched rounds named most often,
	// MismatchProbability its round probability (verifier.Votes).
	MismatchModel       string  `gorm:"not null;default:''"`
	MismatchProbability float64 `gorm:"type:double precision;not null;default:0"`
	ReferenceBuiltAt    string  `gorm:"not null;default:''"`
	Message             string  `gorm:"not null;default:''"`
	CheckedAt           *time.Time
	UpdatedAt           time.Time `gorm:"not null;default:now();autoUpdateTime:false"`
}

func (Result) TableName() string { return Prefix + "results" }

// Run is one past verification of an (account, model): its verdict and
// what its rounds sent and got. The newest few of a pair are kept.
type Run struct {
	ID               int64           `gorm:"primaryKey;index:plg_modelcheck__runs_pair_idx,priority:3"`
	AccountID        int64           `gorm:"not null;index:plg_modelcheck__runs_pair_idx,priority:1"`
	Model            string          `gorm:"not null;index:plg_modelcheck__runs_pair_idx,priority:2"`
	State            string          `gorm:"not null"`
	ReferenceBuiltAt string          `gorm:"not null;default:''"`
	Summary          json.RawMessage `gorm:"type:jsonb;not null;default:'{}'::jsonb"`
	Rounds           json.RawMessage `gorm:"type:jsonb;not null;default:'[]'::jsonb"`
	CheckedAt        time.Time       `gorm:"not null;default:now();autoCreateTime:false"`
}

func (Run) TableName() string { return Prefix + "runs" }
