ALTER TABLE publications DROP CONSTRAINT publications_delivery_mode_check;
ALTER TABLE publications ADD CHECK (delivery_mode IN ('separate', 'forward', 'admin_dm'));
