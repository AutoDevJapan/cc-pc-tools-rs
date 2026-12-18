Set shell = CreateObject("WScript.Shell")
shell.CurrentDirectory = "D:\CC\Tools\discord-ask"
result = shell.Run("""D:\CC\Tools\discord-ask\unattended-runner.exe"" conversation-receiver-tick --drain-agent-results", 0, True)
WScript.Quit result
