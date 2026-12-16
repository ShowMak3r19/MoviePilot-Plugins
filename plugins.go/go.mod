module github.com/ShowMak3r19/MoviePilot-Plugins/plugins.go

go 1.27

require (
	github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk v0.0.0
	gopkg.in/yaml.v3 v3.0.1
)

replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk => ./third_party/pluginsdk
