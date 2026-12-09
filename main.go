package main

import "101weiqi-bot/bot"

func main() {
	bot.BotToken = "$TOKEN"
	bot.Username = "$USERNAME"
	bot.Password = "$PASSWORD"

	bot.CacheDir = "path/to/cachedir"
	bot.CacheFile = "path/to/cachefile.txt"
	bot.HistogramFile = "path/to/histogramfile.png"

	bot.HelpMessage = "DEFAULT_HELP_MESSAGE"

	bot.AttentionURL = "https://www.101weiqi.com/attionuser/"
	bot.HomeURL = "https://www.101weiqi.com/home/"
	bot.LeaderboardURL = "https://www.101weiqi.com/guan/pop/"
	bot.LoginURL = "https://www.101weiqi.com/login/"
	bot.LoginWQURL = "https://www.101weiqi.com/wq/login/"

	bot.Init()
	bot.Run()
}
