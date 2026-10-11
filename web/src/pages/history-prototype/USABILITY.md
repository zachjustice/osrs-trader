# History usability findings

Research date: 2026-10-10. Scope: the throwaway History prototype for
[issue #230](https://github.com/zachjustice/osrs-trader/issues/230).
The operator selected Horizon and asked for a clearer content hierarchy.

## Guidance and its application

1. **Give the core task the strongest visual emphasis.** NN/g explains that
   size, contrast, and grouping direct attention, and recommends making the most
   important content largest. For this page, the operator has identified the
   chart and completed Flips as that content. Application: shrink the standalone
   profit summary, keep it readable near the data, and let the active chart or
   table occupy the main area. This specific layout is our design decision,
   not a dashboard template prescribed by the source.
   [NN/g: Visual hierarchy](https://www.nngroup.com/articles/visual-hierarchy-ux-definition/)

2. **Group controls with the content they affect.** Proximity helps users infer
   relationships; distant controls are easier to overlook. Application: use
   page heading and refresh, then Overview/Flips, then filters, then content.
   Preserve this grouping when controls wrap on phones. Moving refresh near the
   heading is an operator preference consistent with this principle; the source
   does not mandate a particular corner.
   [NN/g: Proximity](https://www.nngroup.com/articles/gestalt-proximity/)

3. **Separate task navigation from filtering.** Carbon uses tabs for related
   categories and places lower-level content switching within tab content.
   Application: Overview and Flips remain task tabs; date and item controls
   follow them. Shared date/item state can persist across tabs without putting
   the controls above navigation. Carbon cautions against using tabs merely to
   change the format of identical content; these views serve different tasks:
   earnings over time versus individual Flip investigation.
   [Carbon: Tabs](https://www.carbondesignsystem.com/building-blocks/core/components/tabs/guidelines)

4. **Use conventional table interactions.** Carbon places sorting in column
   headers, search and filters in the toolbar, and supplementary information in
   expandable rows. It recommends giving tables ample width and using short
   column names. Application: sortable headers with visible direction, compact
   search, and inline accounting details. Remove the outcome dropdown: sorting
   profit exposes winners and losses without changing which results contribute
   to cumulative earnings. That last choice follows the operator's feedback,
   not a general prohibition on outcome filtering. Use “Buy cost” and remove
   the redundant detail heading.
   [Carbon: Data table](https://www.carbondesignsystem.com/building-blocks/core/components/data-table/guidelines)

5. **Remove duplicate visual chrome without losing chart information.** W3C
   calls for a short chart identification and a text alternative conveying
   essential values, relationships, and trends. It shows multiple ways to
   provide that information; a permanently visible duplicate table is not the
   only option. Application: remove “Exact chart values,” keep a meaningful
   chart summary and accessible values, and make point inspection work by
   keyboard and touch as well as hover. A hidden data table alone does not help
   every user: W3C recommends making long descriptions available to everyone.
   These interaction choices need manual verification; citing guidance is not
   an accessibility conformance claim.
   [W3C WAI: Complex images](https://www.w3.org/WAI/tutorials/images/complex/)

## Prototype review criteria

- At desktop and phone widths, the active chart or table dominates; the total,
  page title, and controls support it without forcing unnecessary scrolling.
- Selecting a tab exposes its filters immediately before its content. Filter
  scope remains evident after switching tabs and after responsive wrapping.
- Column sorting reveals high/low profit and oldest/newest completion; sorting
  does not alter totals or the set of completed Flips.
- Refresh is discoverable near the top. Details use short, familiar labels.
- Chart values remain available through pointer, keyboard, and touch after the
  duplicate disclosure is removed.

These are review criteria for mock data, not validated usability-study results.
