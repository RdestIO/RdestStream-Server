#!/bin/sh
# Creates Zitadel's role and database in the shared Postgres server, and
# takes the default CONNECT right on the application database from PUBLIC,
# so the zitadel role cannot open it (its owner, the application role,
# keeps access). The postgres image runs this once, on an empty data
# directory. psql reads the password from the environment (\getenv), so it
# is never on a command line.
set -e
: "${ZITADEL_DB_PASSWORD:?ZITADEL_DB_PASSWORD is not set}"
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<'SQL'
\getenv zpw ZITADEL_DB_PASSWORD
CREATE ROLE zitadel LOGIN PASSWORD :'zpw';
CREATE DATABASE zitadel OWNER zitadel;
REVOKE CONNECT ON DATABASE :"DBNAME" FROM PUBLIC;
SQL
