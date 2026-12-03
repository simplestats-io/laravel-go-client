package rules

import (
	"slices"
	"strings"
)

// MaxUserAgentLength is the longest user agent a person's browser sends. Longer ones count as
// bots before anything parses them.
const MaxUserAgentLength = 1024

// Matched as whole words only: a phone model like CUBOT_X30 or a word like robotics must not
// count.
var botWords = []string{
	"bot", "bots", "robot", "crawl", "crawler", "spider", "slurp", "curl", "wget", "okhttp",
	"libwww", "guzzlehttp", "axios", "scrapy", "phantomjs", "phantom", "lighthouse", "preview",
	"monitor", "monitoring", "uptime", "pingdom", "selenium", "puppeteer", "playwright", "postman",
	"insomnia", "httpie", "aiohttp", "httpx", "ruby", "perl", "reqwest", "feed", "rss", "archiver",
	"validator", "checker", "fetcher", "scanner",
}

// Matched anywhere: named bots and library signatures specific enough to never be part of a
// browser's or a device's name.
var botSignatures = []string{
	"googlebot", "adsbot", "bingbot", "msnbot", "yandexbot", "baiduspider", "duckduckbot",
	"applebot", "petalbot", "ahrefsbot", "semrushbot", "mj12bot", "dotbot", "bytespider",
	"amazonbot", "gptbot", "claudebot", "perplexitybot", "ccbot", "slackbot", "twitterbot",
	"linkedinbot", "discordbot", "telegrambot", "whatsapp", "facebookexternalhit", "facebot",
	"uptimerobot", "python-requests", "python-urllib", "go-http-client", "http-client",
	"httpclient", "node-fetch", "java/", "php/", "dart:io",
}

// Native app networking stacks: iOS (MyApp/1.2 CFNetwork/1410 Darwin/22.6.0) and Android
// (Dalvik/2.1.0 (Linux; U; Android 13; ...)). Matomo counts those as mobile apps.
var nativeAppSignatures = []string{"cfnetwork/", "dalvik/"}

// IsOversizedUserAgent reports a user agent longer than any browser's.
func IsOversizedUserAgent(userAgent string) bool {
	return len(userAgent) > MaxUserAgentLength
}

// IsBot reports a user agent that is no person's browser: empty, oversized, headless, a known
// bot, an HTTP library, or anything that neither looks like a browser nor like a native app.
// It is a heuristic with the semantics of php-client's Bot::isBot, which uses Matomo's device
// detector: coarser, unusual apps and new bots slip either way.
func IsBot(userAgent string) bool {
	if userAgent == "" || IsOversizedUserAgent(userAgent) {
		return true
	}

	lower := strings.ToLower(userAgent)

	// Matomo treats headless browsers as regular browsers, so the token is matched directly.
	if strings.Contains(lower, "headless") {
		return true
	}

	for _, signature := range botSignatures {
		if strings.Contains(lower, signature) {
			return true
		}
	}

	if hasVersionedBotName(lower) || hasBotWord(lower) {
		return true
	}

	if strings.HasPrefix(lower, "mozilla/") || strings.HasPrefix(lower, "opera/") {
		return false
	}

	for _, signature := range nativeAppSignatures {
		if strings.Contains(lower, signature) {
			return false
		}
	}

	return true
}

func hasBotWord(lower string) bool {
	for word := range strings.FieldsFuncSeq(lower, func(r rune) bool {
		return r >= 0x80 || !isASCIIAlphanumeric(byte(r))
	}) {
		if slices.Contains(botWords, word) {
			return true
		}
	}

	return false
}

// hasVersionedBotName finds unlisted bots, which name themselves with a version (SomeBot/1.0),
// something a device name never has.
func hasVersionedBotName(lower string) bool {
	rest := lower
	offset := 0
	for {
		index := strings.Index(rest, "bot/")
		if index < 0 {
			return false
		}

		position := offset + index
		if position > 0 && isASCIIAlphanumeric(lower[position-1]) {
			return true
		}

		offset = position + len("bot/")
		rest = lower[offset:]
	}
}
