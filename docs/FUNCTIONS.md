

## Function Declaration Syntax

### Block Terminator Rule
**Multi-line function bodies REQUIRE `$` terminator.**

## Example of function declaration with parameters and multiple return type
```ahoy
func_name :: |name:string, phone:int| string, int:
	print|"Name: %s, Phone: %d\n", name, phone|;
	return name, phone
$
```

## store function with multiple returns
bob, bobs_phone: func_name|"Bob", 1234567890|


## feature list:
- function hoisting like JavaScript (can call functions before declaration )

## Shared-type parameter groups

Several parameters that share one type can be written as a parenthesized
group, with the type after the last name:

```ahoy
@ draw_quad |(p0, p1, p2, p3, p4, p5, p6, p7: float), tint: int| void:
	print(p0)
$

@ sum3 |(a, b, c: int)| int:
	return a + b + c
$
```

- Each name becomes an ordinary parameter in source order, so callers pass
  them positionally: `sum3(1, 2, 3)`.
- A group may be mixed with regular parameters:
  `|(x, y: float), tint: int|`.
- Parentheses are required. Without them `p0, p1, p2: int` keeps its old
  meaning (two untyped/generic parameters followed by one `int`).
- A group must have a type and cannot have a default value.
- The type must be inside the parentheses. `(p0, p1): float` is rejected with
  a diagnostic; grouped parameters have exactly one spelling.
- The same syntax works in contracts and receiver methods, which keeps long
  generated tables readable:

```ahoy
contract Renderer:
	lights2d_shadow_quad |(p0, p1, p2, p3, p4, p5, p6, p7: float)| void
$

@ (self NullBackend) lights2d_shadow_quad |(p0, p1, p2, p3, p4, p5, p6, p7: float)| void:
	null_l2_quad(p0, p1, p2, p3, p4, p5, p6, p7)
$
```
