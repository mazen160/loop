_loop_complete() {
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
