# Print Statements

`print(...)` prints each argument followed by a newline. Pass several values
separated by commas; strings are data (a `%` is never a format string).

```ahoy
print("Hello, World!")
print("count:", 42)
name: "Alice"
print(f"Hello {name}")
```

There is exactly one print spelling. The old `ahoy(...)` shorthand was removed
and is a compile error; `ahoy` now only starts a task:

```ahoy
ahoy load(level)        ? start a task (implicit wait group)
```

C's `printf`/`sprintf` are available as imported C functions when a C header is
imported, but ordinary Ahoy code should use `print` and f-strings.
