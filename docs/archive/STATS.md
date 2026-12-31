# Statistics (`stats.*`)

Small helpers over arrays. All live in the `stats` namespace; no import is
needed. `mean`/`avg` and `median` consider numeric elements (`int`, `float`)
and ignore other types.

```ahoy
xs: [3, 1, 2, 1]
m: stats.mean(xs)    ? 1.75  (stats.avg is the same function)
med: stats.median(xs) ? 1.5
mo: stats.mode(xs)   ? [1]  (array of the most frequent value(s))
first: stats.head(xs, 2) ? [3, 1]
```

## Keys with the highest values

`sort_values()` returns only values, so it loses the key association. Use
`dict.sort_keys_by_value()` when you need the keys too:

```ahoy
counts: <"b": 2, "a": 1, "c": 2>
top: stats.head(counts.sort_keys_by_value().reverse(), 2)  // ["b", "c"]
```

## Combining with dict sorting

`dict.sort_keys()` returns `array[string]` and `dict.sort_values()` returns
`array`, so ordinary array methods work on the result. Calls and method chains
are expressions, so these can be combined:

```ahoy
counts: <"b": 2, "a": 1, "c": 2>
top10: stats.head(counts.sort_values().reverse(), 10)
```

Naming intermediate results is still clearer when a step can fail.

Because `reverse()` (and `sort`, `shuffle`, `push`, `fill`, `remove`) return
the receiver itself, the compiler tracks the binding as an alias and frees the
array only once.

## Reference

| Call | Returns | Notes |
|---|---|---|
| `stats.mean(xs)` | `float` | `0.0` for no numeric elements |
| `stats.avg(xs)` | `float` | alias of `mean` |
| `stats.median(xs)` | `float` | average of the two middle values for even counts |
| `stats.mode(xs)` | `array` | one or more most frequent values, types preserved |
| `stats.head(xs, n)` | `array` | first `min(n, xs.length)` elements, types preserved |
