# Count Suggestions used for buy Offers in the free allowance

The Free tier consumes its Recommendation allowance when a user places a buy
Offer based on a Suggestion, and Skips remain free so users can reject
unsuitable trades. This permits unlimited browsing through Skips while the
allowance is available, including the ability to read and copy advice without
an app-recorded acceptance. The API must account for accepted use independently
of polling and retries, so background activity cannot spend the allowance.
