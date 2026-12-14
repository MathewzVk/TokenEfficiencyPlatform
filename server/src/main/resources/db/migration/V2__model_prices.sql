-- Intentionally empty of data: prices are loaded via the import-prices CLI.
-- A price is valid from effective_from until the next row (by effective_from)
-- for the same (provider, model).
CREATE TABLE model_prices (
    id                    BIGSERIAL PRIMARY KEY,
    provider              TEXT           NOT NULL,
    model                 TEXT           NOT NULL,
    input_per_mtok        NUMERIC(18, 8) NOT NULL CHECK (input_per_mtok >= 0),
    cached_input_per_mtok NUMERIC(18, 8) CHECK (cached_input_per_mtok >= 0),
    output_per_mtok       NUMERIC(18, 8) NOT NULL CHECK (output_per_mtok >= 0),
    effective_from        TIMESTAMPTZ    NOT NULL,
    created_at            TIMESTAMPTZ    NOT NULL DEFAULT now(),
    UNIQUE (provider, model, effective_from)
);
