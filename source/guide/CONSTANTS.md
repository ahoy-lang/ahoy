# Constants

Constants are declared with `::` and cannot be reassigned:

```ahoy
MAX_SIZE::int= 100
API_KEY::string= "secret"
TIMEOUT:: 30          ? type inferred
```

Constant names use `SCREAMING_SNAKE_CASE`. A lowercase name after `::` is an
error, because Ahoy uses casing to tell constants from ordinary variables:

<!-- doc-check: skip -->
```ahoy
my_const::int= 102    ? error: must be SCREAMING_SNAKE_CASE
MY_CONST::int= 102    ? ok
```

## Grouping constants of the same type

Adjacent constants with the same type can share one declaration. The type is
written once after the closing parenthesis:

```ahoy
(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40,
 HEART_ICON_SIZE_HAND = 16, ARROW_ICON_SIZE_HAND = 16)::int
```

Every name has an explicit value here, so this is the correct spelling. A
shared value can be written once after the type instead:

```ahoy
(A, B)::float = 0.5
```

An explicit per-name value overrides the shared value:

```ahoy
(HEART_ICON_SIZE = 32, ARROW_ICON_SIZE = 40,
 HEART_ICON_SIZE_HAND, ARROW_ICON_SIZE_HAND)::int = 16
```

`HEART_ICON_SIZE` stays `32`, `ARROW_ICON_SIZE` stays `40`, and both hand
sizes become `16`. A bare name with neither its own value nor a shared value is
an error; constants are always initialized.

Grouped constants expand to ordinary declarations, so constant folding, hot
reload getters, duplicate checks and scope behavior are identical to writing
each name with `::` separately. The formatter groups adjacent same-type
constants automatically, preserves a hand-written group, and wraps a group
inside its parentheses at the configured width:

```ahoy
(FIRST_CONSTANT_NAME_LONG = 123, SECOND_CONSTANT_NAME_LONG = 456,
  THIRD_CONSTANT_NAME_LONG = 789)::int
```

Trailing comments on individual constants do not block grouping. The
formatter hoists them above the group in source order, so they are not lost:

```ahoy
? Cards appear at 75% down screen
(HAND_Y_OFFSET_RATIO = 0.75, HAND_CARD_SPACING = 133.0)::float
```
