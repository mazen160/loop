package loop

import "fmt"

func (a application) completion(shell string) error {
	var script string
	switch shell {
	case "bash":
		script = `_loop_complete() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  local words="run once schedule enable disable daemon service status env logs next add edit rm ls import skill completion version upgrade man help"
  case "${COMP_WORDS[1]}" in
    schedule) words="list enable disable"; if (( COMP_CWORD > 2 )); then words="$(loop ls --ids)"; fi ;;
    service) words="enable disable status start stop restart install uninstall" ;;
    import) words="crontab cron.d" ;;
    skill) words="install print" ;;
    completion) words="bash zsh fish" ;;
    run|once|enable|disable|status|env|logs|next|edit|rm) words="$(loop ls --ids)" ;;
  esac
  COMPREPLY=( $(compgen -W "$words" -- "$cur") )
}
complete -F _loop_complete loop
`
	case "zsh":
		script = `#compdef loop
_loop() {
  local -a choices
  if (( CURRENT == 2 )); then
    choices=(run once schedule enable disable daemon service status env logs next add edit rm ls import skill completion version upgrade man help)
  else
    case "$words[2]" in
      schedule) if (( CURRENT == 3 )); then choices=(list enable disable); else choices=("${(@f)$(loop ls --ids)}"); fi ;;
      service) choices=(enable disable status start stop restart install uninstall) ;;
      import) choices=(crontab cron.d) ;;
      skill) choices=(install print) ;;
      completion) choices=(bash zsh fish) ;;
      run|once|enable|disable|status|env|logs|next|edit|rm) choices=("${(@f)$(loop ls --ids)}") ;;
    esac
  fi
  compadd -- "${choices[@]}"
}
compdef _loop loop
`
	case "fish":
		script = `complete -c loop -f
complete -c loop -n '__fish_use_subcommand' -a 'run once schedule enable disable daemon service status env logs next add edit rm ls import skill completion version upgrade man help'
complete -c loop -n '__fish_seen_subcommand_from run once status env logs next edit rm enable disable' -a '(loop ls --ids)'
complete -c loop -n '__fish_seen_subcommand_from schedule; and not __fish_seen_subcommand_from list enable disable' -a 'list enable disable'
complete -c loop -n '__fish_seen_subcommand_from service' -a 'enable disable status start stop restart install uninstall'
complete -c loop -n '__fish_seen_subcommand_from import' -a 'crontab cron.d'
complete -c loop -n '__fish_seen_subcommand_from skill' -a 'install print'
complete -c loop -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'
`
	case "powershell":
		script = `Register-ArgumentCompleter -Native -CommandName loop -ScriptBlock {
  param($wordToComplete, $commandAst, $cursorPosition)
  $commands = @('run','once','schedule','enable','disable','daemon','service','status','env','logs','next','add','edit','rm','ls','import','skill','completion','version','upgrade','man','help')
  $elements = $commandAst.CommandElements
  if ($elements.Count -le 2) {
    $words = $commands
  } else {
    $sub = $elements[1].Extent.Text
    switch ($sub) {
      'schedule' { $words = @('list','enable','disable'); if ($elements.Count -gt 3) { $words = loop ls --ids } }
      'service' { $words = @('enable','disable','status','start','stop','restart','install','uninstall') }
      'import' { $words = @('crontab','cron.d') }
      'skill' { $words = @('install','print') }
      'completion' { $words = @('bash','zsh','fish','powershell') }
      { $_ -in @('run','once','enable','disable','status','env','logs','next','edit','rm') } { $words = loop ls --ids }
      default { $words = $commands }
    }
  }
  $words | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
  }
}
`
	default:
		return fmt.Errorf("%w: completion requires bash, zsh, fish, or powershell", errUsage)
	}
	_, err := fmt.Fprint(a.stdout, script)
	return err
}
