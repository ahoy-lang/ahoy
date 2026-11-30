module ahoy/source

go 1.27

require (
	ahoy v0.0.2
	ccompiler v0.0.0
	github.com/fsnotify/fsnotify v1.7.0
)

require golang.org/x/sys v0.4.0 // indirect

replace ahoy => ../pkg

replace ccompiler => ../../ahoy-sea-compiler
