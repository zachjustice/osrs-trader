// `gh run view --json` shapes of a PR CI run, for the tests that read CI
// through gh-pr-state.mjs's ciFromRun. Not a *.test.mjs file, so `node --test`
// loads it only through those tests' imports.

export function job(name, conclusion, status = "completed") {
  return { name, status, conclusion: status === "completed" ? conclusion : "" };
}

export function run(overrides = {}) {
  return {
    databaseId: 7,
    status: "completed",
    conclusion: "success",
    jobs: [job("changes", "success"), job("go", "success"), job("web", "skipped")],
    ...overrides,
  };
}
