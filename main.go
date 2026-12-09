package main

import "101weiqi-bot/bot"

func main() {
	bot.BotToken = "$TOKEN"
	bot.Username = "$USERNAME"
	bot.Password = "$PASSWORD"

	bot.CacheDir = "cache"
	bot.CacheFile = "cache/friends.txt"
	bot.HistogramFile = "cache/histogram.png"

	bot.HelpMessage = "Usage:\n!profile <username> [-ftg]\n!compare <user1> <user2> [-ftg]\nFlags: -f (refresh cache), -t (truncate output), -g (plot histogram)"

	bot.AttentionURL = "https://www.101weiqi.com/attionuser/"
	bot.HomeURL = "https://www.101weiqi.com/home/"
	bot.LeaderboardURL = "https://www.101weiqi.com/guan/pop/"
	bot.LoginURL = "https://www.101weiqi.com/login/"
	bot.LoginWQURL = "https://www.101weiqi.com/wq/login/"

	bot.Init()
	bot.Run()
}
