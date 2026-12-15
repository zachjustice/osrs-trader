// Exact matrix names from pr-ci.yml. Both the merge guard and the failure
// report use the driver's list, never definitions from the candidate branch.
const matrix = (job, suites) => suites.map(suite => `${job} (${suite})`);

export const raceJobs = matrix("go-tests", ["backtest", "journal", "tradelog/web", "long", "rest"]);
export const plainJobs = matrix("go-tests", ["plain"]);
export const webJobs = matrix("web-tests", ["frontend", "1/3", "2/3", "3/3"]);
export const scriptJobs = matrix("script-tests", ["release", "automation"]);
export const e2eJobs = matrix("e2e", [
  "cli", "integrations", "journeys-phone", "journeys-phone-ab",
  "journeys-tablet", "journeys-tablet-ab", "journeys-desktop", "journeys-desktop-ab",
]);
