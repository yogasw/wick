# tableflip (in-tree copy)

Copy of the `github.com/yogasw/tableflip` fork of `github.com/cloudflare/tableflip`
(fork commit `5d2b4d66db86`), which avoids the `faccessat2` syscall that some
Android/termux kernels reject.

It lives in-tree instead of behind a `replace` directive in go.mod because
`go install github.com/yogasw/wick@<version>` refuses a module whose go.mod
carries a `replace`. Tests of the upstream package are not copied.

License: BSD 3-Clause, see LICENSE.
