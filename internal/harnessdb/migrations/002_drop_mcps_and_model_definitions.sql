-- +goose Up
ALTER TABLE sessions DROP COLUMN mcps;
ALTER TABLE sessions DROP COLUMN model_definition;
ALTER TABLE turns DROP COLUMN mcp_failures;

-- +goose Down
ALTER TABLE sessions ADD COLUMN mcps BLOB NOT NULL DEFAULT '[]' CHECK (json_valid(mcps) AND json_type(mcps) = 'array');
ALTER TABLE sessions ADD COLUMN model_definition BLOB CHECK (model_definition IS NULL OR (json_valid(model_definition) AND json_type(model_definition) = 'object'));
ALTER TABLE turns ADD COLUMN mcp_failures BLOB NOT NULL DEFAULT '[]' CHECK (json_valid(mcp_failures) AND json_type(mcp_failures) = 'array');
