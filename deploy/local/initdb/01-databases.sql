-- One database per Aurora cluster, one schema and role per service (ADR-0007, HLA service catalog).
-- Local only: passwords equal role names. Never reuse these anywhere else.
CREATE DATABASE accounts;
CREATE DATABASE platform;
CREATE DATABASE trip;
CREATE DATABASE ledger;

CREATE ROLE identity       LOGIN PASSWORD 'identity';
CREATE ROLE driver_supply  LOGIN PASSWORD 'driver_supply';
CREATE ROLE maps           LOGIN PASSWORD 'maps';
CREATE ROLE pricing        LOGIN PASSWORD 'pricing';
CREATE ROLE notification   LOGIN PASSWORD 'notification';
CREATE ROLE trust_safety   LOGIN PASSWORD 'trust_safety';
CREATE ROLE trip           LOGIN PASSWORD 'trip';
CREATE ROLE dispatch       LOGIN PASSWORD 'dispatch';
CREATE ROLE payments       LOGIN PASSWORD 'payments';
CREATE ROLE ledger         LOGIN PASSWORD 'ledger';
