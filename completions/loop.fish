complete -c loop -f
complete -c loop -n '__fish_use_subcommand' -a 'run once schedule enable disable daemon service status env logs next add edit rm ls import skill completion version upgrade man help'
complete -c loop -n '__fish_seen_subcommand_from run once status env logs next edit rm enable disable' -a '(loop ls --ids)'
complete -c loop -n '__fish_seen_subcommand_from schedule; and not __fish_seen_subcommand_from list enable disable' -a 'list enable disable'
complete -c loop -n '__fish_seen_subcommand_from service' -a 'enable disable status start stop restart install uninstall'
complete -c loop -n '__fish_seen_subcommand_from import' -a 'crontab cron.d'
complete -c loop -n '__fish_seen_subcommand_from skill' -a 'install print'
complete -c loop -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'
