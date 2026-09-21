# flip page shells

This Vite app builds the data-free page shells served by `flip web` at the
explicitly registered `/login`, `/`, `/account`, and `/account/sessions`
routes. It does not authenticate a caller, inspect `return_to`, or fetch
Account, Portfolio, credential, or session data. Those interfaces belong to
later features.

```sh
npm ci
npm run lint
npm run build
```

The generated `dist/` directory is gitignored. Build it before compiling and
running the compiled-server page-navigation e2e tests. The server locates it
beside `bin/flip` and exposes only `index.html`, `/assets/*`, and the favicon;
it never mounts `dist/` as a catch-all filesystem.
