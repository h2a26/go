-- Parameter sets (ADR-0018, conventions §7), the same in every owning service: copied
-- from internal/params/schema.sql as that service's next migration (a test checks).
CREATE TABLE param_sets (
    name            text        NOT NULL,
    scope           text        NOT NULL DEFAULT '',
    version         int         NOT NULL CHECK (version > 0),
    state           text        NOT NULL CHECK (state IN ('PENDING_APPROVAL', 'SCHEDULED', 'ACTIVE', 'SUPERSEDED', 'REJECTED')),
    body            jsonb       NOT NULL,
    four_eyes       boolean     NOT NULL,
    -- The active version the proposal was merged onto; 0 for the seed.
    base_version    int         NOT NULL DEFAULT 0,
    proposed_by     text        NOT NULL,
    proposed_at     timestamptz NOT NULL,
    reason          text        NOT NULL,
    decided_by      text        NOT NULL DEFAULT '',
    decided_at      timestamptz,
    decision_reason text        NOT NULL DEFAULT '',
    activate_at     timestamptz,
    activated_at    timestamptz,
    PRIMARY KEY (name, scope, version)
);

-- At most one active version per set.
CREATE UNIQUE INDEX param_sets_one_active ON param_sets (name, scope) WHERE state = 'ACTIVE';
CREATE INDEX param_sets_due ON param_sets (activate_at) WHERE state = 'SCHEDULED';

-- A version is never edited or deleted, only moved along its lifecycle: replaying a
-- decision by its version must find what was in force (NFR §3 invariant 5).
CREATE FUNCTION param_sets_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP IN ('DELETE', 'TRUNCATE') THEN
        RAISE EXCEPTION 'param_sets rows are never deleted';
    END IF;
    IF NEW.name <> OLD.name OR NEW.scope <> OLD.scope OR NEW.version <> OLD.version
        OR NEW.body <> OLD.body OR NEW.four_eyes <> OLD.four_eyes OR NEW.base_version <> OLD.base_version
        OR NEW.proposed_by <> OLD.proposed_by OR NEW.proposed_at <> OLD.proposed_at OR NEW.reason <> OLD.reason THEN
        RAISE EXCEPTION 'param_sets % %/v%: a proposal is immutable', OLD.name, OLD.scope, OLD.version;
    END IF;
    IF NEW.state <> OLD.state AND NOT (
           (OLD.state = 'PENDING_APPROVAL' AND NEW.state IN ('SCHEDULED', 'ACTIVE', 'REJECTED'))
        OR (OLD.state = 'SCHEDULED' AND NEW.state IN ('ACTIVE', 'REJECTED'))
        OR (OLD.state = 'ACTIVE' AND NEW.state = 'SUPERSEDED')) THEN
        RAISE EXCEPTION 'param_sets % %/v%: % -> % is not allowed', OLD.name, OLD.scope, OLD.version, OLD.state, NEW.state;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER param_sets_guard BEFORE UPDATE OR DELETE ON param_sets
    FOR EACH ROW EXECUTE FUNCTION param_sets_guard();
CREATE TRIGGER param_sets_no_truncate BEFORE TRUNCATE ON param_sets
    FOR EACH STATEMENT EXECUTE FUNCTION param_sets_guard();
