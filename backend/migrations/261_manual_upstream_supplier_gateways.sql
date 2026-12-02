-- One supplier can use several gateways. Merged supplier metadata remains
-- available for recovery; account credentials and routing are not rewritten.
ALTER TABLE manual_upstream_suppliers
    ADD COLUMN gateway_urls JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN merged_into_id BIGINT REFERENCES manual_upstream_suppliers(id),
    ADD CONSTRAINT manual_supplier_gateway_urls_array CHECK (jsonb_typeof(gateway_urls) = 'array'),
    ADD CONSTRAINT manual_supplier_merge_not_self CHECK (merged_into_id IS DISTINCT FROM id);
