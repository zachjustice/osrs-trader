// format.js is how the history page writes counts and gp amounts.

export const counts = new Intl.NumberFormat()
export const gp = value => `${counts.format(value)} gp`
