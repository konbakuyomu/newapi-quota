-- What the quota service may do in New API's PostgreSQL database. Run once, as the owner of New API's
-- tables (or a superuser), in New API's database, before the service starts for the first time:
--
--   psql -v ON_ERROR_STOP=1 -v role=newapi_quota -v password='a long random password' -f privileges.sql
--
-- The service gets a schema of its own (quota) for its tables. Of New API's tables it may only read
-- the columns listed here: no channel keys, no passwords, no tokens, and it can write none of them.
-- Running the file again is safe; it also resets the role's password to the one given.

SELECT format('CREATE ROLE %I LOGIN', :'role')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'role') \gexec
ALTER ROLE :"role" PASSWORD :'password';

CREATE SCHEMA IF NOT EXISTS quota AUTHORIZATION :"role";

-- New API's tables are found through the search path; the service's own are always written quota.name.
GRANT USAGE ON SCHEMA public TO :"role";
GRANT SELECT (id, user_id, created_at, type, quota, channel_id, model_name, request_id, other) ON public.logs TO :"role";
GRANT SELECT ("group", model, channel_id, enabled) ON public.abilities TO :"role";
GRANT SELECT (id, name, status, "group", models) ON public.channels TO :"role";
GRANT SELECT (id, username, display_name, "group", role, status, quota) ON public.users TO :"role";
