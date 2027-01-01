Register-ArgumentCompleter -Native -CommandName loop -ScriptBlock {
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
