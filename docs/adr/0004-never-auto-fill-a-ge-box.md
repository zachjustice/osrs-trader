---
status: accepted
---

# Never auto-fill a GE price or quantity box

The plugin could fill or open a Price/Quantity Prompt automatically the
moment it has a suggestion ready, which would cut operator friction. We
reject this: an unattended fill or focus risks placing or mis-setting a
real Grand Exchange offer without the operator's direct intent, which can
break the game's GE rules. Fill and Focus run only from a hotkey press or a
button click; no code path opens or writes a box on its own.
