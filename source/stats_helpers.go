package main

var statsPrototypes = map[string]string{
	"stats_mean":   "double ahoy_stats_mean(AhoyArray* xs);",
	"stats_median": "double ahoy_stats_median(AhoyArray* xs);",
	"stats_mode":   "AhoyArray* ahoy_stats_mode(AhoyArray* xs);",
	"stats_head":   "AhoyArray* ahoy_stats_head(AhoyArray* xs, int n);",
}

// writeStatsHelperFunctions emits only the stats.* helpers the program uses.
func (gen *CodeGenerator) writeStatsHelperFunctions() {
	if len(gen.statsBuiltins) == 0 {
		return
	}
	gen.arrayImpls = true
	for _, name := range []string{"stats_mean", "stats_median", "stats_mode", "stats_head"} {
		if !gen.statsBuiltins[name] {
			continue
		}
		gen.funcForwardDecls.WriteString(statsPrototypes[name] + "\n")
		if fn, ok := BuiltinFuncs[name]; ok {
			gen.funcDecls.WriteString(fn.Code)
			gen.funcDecls.WriteString("\n")
		}
	}
}
