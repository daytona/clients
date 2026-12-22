**Click counts, held modifiers and horizontal scroll in computer use** —
`mouse.click()` takes `clicks` (1 to 10, ahead of `double`; `clicks=3` selects
a line in most applications) and `modifiers`, `mouse.drag()` and
`mouse.scroll()` take `modifiers` (held for the action and released
afterwards, except one already held through `keyboard.down()`, which stays
held), and `mouse.scroll()` also scrolls `left` / `right`, in Python,
TypeScript and Go (`ComputerUseClickOptions.Clicks` / `Modifiers`,
`Modifiers` on the drag and scroll options, `ComputerUseScrollLeft` /
`ComputerUseScrollRight`).
