# RuneLite Plugin Hub release

Edit only [the plugin in the main repo](../). The public
`zachjustice/quality-flipping-algorithm-plugin` repository is a generated
copy. Its commit messages identify the source commits. The [player and
reviewer guide](../README.md) travels with it.

## Local preflight

From the main repository root with Git, Bash and JDK 11, select a trusted
commit containing this release layout. The output directory must be new.

```sh
runelite-plugin/hub/preflight.sh HEAD "$(mktemp -d)/plugin"
```

This exports committed Java sources, the runtime icon (also copied to the
listing root), notices, README, properties and LICENSE if present. Add new
resources to the allowlist in preflight.sh. The selected commit's Gradle
wrapper, verification metadata and locks build the export in a temporary
directory. The [Hub standard build](https://github.com/runelite/plugin-hub#build-type)
supplies its own build files. Compare its client target with the version
printed by preflight before submitting.

Exit 2 leaves the export available for inspection and blocks publishing.
Check the output for a missing license or possible forbidden calls. The
source scan covers previously identified GE, Gson, OkHttp and thread
patterns. Only Hub CI and reviewers can assess the full API and policy
rules. Run `runelite-plugin/hub/test.sh` for a disposable local mirror test.

## Maintainer decisions on #947

- Review [the proposed BSD 2-Clause terms](BSD-2-Clause.proposed), holder
  and year. The proposal grants no license. If approved, copy it to
  `runelite-plugin/LICENSE` and commit it with the plugin. Scope approval
  to the plugin and icon. Leave server and web licensing unchanged.
- Check redistribution rights to the icon introduced in 29d1e8b1 and
  the installed binaries referenced in the [provenance notes](../README.md#third-party-references).
  The exact installed revisions are unknown. Compare the retained constants
  and implementation with upstream. The bundled notices pin the upstream
  license texts reviewed, not the binaries. Preserve them in source and
  packaged distributions, adding any other applicable notices before release.
- Confirm QFA branding and the proposed marker filename `flip-copilot`
  with reviewers. The old name resembles Flipping Copilot. The marker
  matches the plugin descriptor and storage directory. A rename needs
  a storage plan for saved connections and queued offers.
- Run the [reviewer steps](../README.md#for-reviewers) in RuneLite. Disclose
  the limits and paid capacity under the [paid service rule](https://github.com/runelite/runelite/wiki/Rejected-or-Rolled-Back-Features#plugins-which-interface-with-paid-external-services).
  Approval is uncertain. Request review of the loopback callback, networking,
  Filepath.Unchecked, search row and explicit Fill. Keep manual confirmation.

## Enable the one-way copy

After approval and merge to main, run once as the maintainer with GitHub
CLI authenticated and permission to create the public repository, manage
deploy keys and set Actions secrets and variables.

```sh
runelite-plugin/hub/enable-mirror.sh
```

This creates the empty public repository, adds a write deploy key scoped
to it, stores the private key in the source repository's Actions secret
`PLUGIN_MIRROR_KEY`, enables `PLUGIN_MIRROR_ENABLED` and starts the first
sync. It stops if the repository already exists. For a partial setup,
inspect the failed step before resuming. Set the variable to false to pause.

The [workflow](../../.github/workflows/plugin-mirror.yml) checks current main
on plugin changes and manual runs. It only pushes changed trees and never
force-pushes. Direct edits in the copy will be replaced on the next sync.
After a failure, fix the source and rerun the workflow.

## Submit or update

Follow the [submission guide](https://github.com/runelite/plugin-hub#submitting-a-plugin).
After a successful sync, inspect the mirror and use the reviewed **mirror**
commit printed by the workflow. To prepare a marker for the current tip
in a clean Plugin Hub fork, run from the source checkout with HUB set to
the fork's local path.

```sh
commit=$(git ls-remote --exit-code https://github.com/zachjustice/quality-flipping-algorithm-plugin.git refs/heads/main | cut -f1)
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] &&
  sed "s/REPLACE_WITH_FULL_MIRROR_COMMIT/$commit/" runelite-plugin/hub/flip-copilot.template > "${HUB:?}/plugins/flip-copilot"
```

Review the proposed warning, open the marker-only PR yourself and record
the pinned commit, checks and review outcome on #947. Subsequent mirror
pushes leave the Hub pin unchanged.
