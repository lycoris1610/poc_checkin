-- +goose Up
-- Phase 2: per-role checklist templates, versioned.

-- version is +1 on every change to the template or any of its items, so a
-- check-in can record exactly which version the user filled in.
CREATE TABLE checklist_templates (
    id          uuid PRIMARY KEY,
    role_id     uuid NOT NULL REFERENCES roles(id),
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    version     integer NOT NULL DEFAULT 1 CHECK (version >= 1),
    is_active   boolean NOT NULL DEFAULT true,
    created_by  uuid REFERENCES users(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX checklist_templates_role_id_idx ON checklist_templates(role_id);
CREATE TRIGGER checklist_templates_updated_at BEFORE UPDATE ON checklist_templates
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Items are archived, never deleted: past check-ins keep pointing at them.
-- item_type can't change after creation (answers already stored would no longer fit).
CREATE TABLE checklist_items (
    id          uuid PRIMARY KEY,
    template_id uuid NOT NULL REFERENCES checklist_templates(id),
    label       text NOT NULL,
    item_type   text NOT NULL CHECK (item_type IN ('checkbox', 'text', 'number', 'select', 'photo')),
    options     jsonb NOT NULL DEFAULT '{}'::jsonb,
    is_required boolean NOT NULL DEFAULT false,
    sort_order  integer NOT NULL DEFAULT 0,
    archived_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX checklist_items_template_id_idx ON checklist_items(template_id, sort_order);
CREATE TRIGGER checklist_items_updated_at BEFORE UPDATE ON checklist_items
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS checklist_items;
DROP TABLE IF EXISTS checklist_templates;
