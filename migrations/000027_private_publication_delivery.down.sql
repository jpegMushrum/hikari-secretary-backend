-- The stored delivery still points to the same personal chat on rollback.
UPDATE publications SET delivery_mode='separate' WHERE delivery_mode='admin_dm';
ALTER TABLE publications DROP CONSTRAINT publications_delivery_mode_check;
ALTER TABLE publications ADD CHECK (delivery_mode IN ('separate', 'forward'));
