package i18n

// English for «Смотреть вместе» (internal/api/together*.go, internal/notify/together.go).
func init() {
	Register(EN, map[string]string{
		"Голосовой сервис не настроен":                    "The voice service is not set up",
		"Голосовой сервис выключен":                       "The voice service is turned off",
		"Голосовой сервис не отвечает":                    "The voice service is not answering",
		"Голосовой сервис недоступен":                     "The voice service is unavailable",
		"Выберите, кого позвать":                          "Choose who to ask",
		"Этого профиля нет среди тех, кого можно позвать": "This profile is not among those you can ask",
		"Позвать «%s» нельзя: %s":                         "You can’t ask “%s”: %s",
		"Этот тайтл вам недоступен: %s":                   "This title isn’t available to you: %s",
		"В сеансе не больше четырёх участников":           "A session holds four people at most",
		"Сеанс заполнен":                                  "The session is full",
		"Приглашение устарело":                            "The invitation is out of date",
		"Это нельзя смотреть вместе":                      "This can’t be watched together",
		"Можно перейти только к соседней серии":           "Only the next or the previous episode can be started",
		"Эту серию нельзя включить: «%s» — %s":            "This episode can’t be started: “%s” — %s",
		"Вы уже в сеансе":                                 "You are already in the session",
		"Слишком часто":                                   "Too often",
		"Вы не в сеансе":                                  "You are not in the session",
		"Неверное состояние просмотра":                    "Invalid playback state",
		"Смотреть вместе":                                 "Watch Together",
		"%s зовёт смотреть «%s»":                          "%s invites you to watch “%s”",
		"%s зовёт смотреть вместе: %s":                    "%s invites you to watch together: %s",
		"Присоединиться":                                  "Join",
	})
}
