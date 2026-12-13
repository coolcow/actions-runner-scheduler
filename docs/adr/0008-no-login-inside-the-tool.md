# The overview has no login of its own

The page and its own endpoints carry no authentication. They belong behind a reverse proxy with a login: the optional Caddy profile of the compose files, or the proxy you already have (Authelia, oauth2-proxy, Traefik). Programs use tokens (ADR 0007) and get past the login only on exact paths. A login of its own would mean sessions, password storage or OIDC, with dependencies and security code that proxies already do better (ADR 0005).
