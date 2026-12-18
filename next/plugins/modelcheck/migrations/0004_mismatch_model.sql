-- modelcheck 0004: the model the mismatched rounds of a verdict named most
-- often (a tie to the higher round probability) and that probability (0.3.0).
-- The automatic disable names it; top_model stays the mean ranking's top.
-- '' and 0 on results from before, and without a mismatched round.

ALTER TABLE plg_modelcheck__results
    ADD COLUMN IF NOT EXISTS mismatch_model       text             NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS mismatch_probability double precision NOT NULL DEFAULT 0;
