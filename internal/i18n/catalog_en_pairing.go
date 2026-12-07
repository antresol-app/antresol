package i18n

// English for sign-in on a TV by QR code (/api/auth/pair/*).
func init() {
	Register(EN, map[string]string{
		"Код не найден или устарел": "The code is unknown or has expired",
		"Слишком много открытых запросов на вход. Попробуйте через минуту": "Too many open sign-in requests. Try again in a minute",
		"Вход отклонён": "Sign-in was declined",
		"Код устарел":   "The code has expired",
		"Детский профиль может подтвердить вход только в свой профиль": "A kid profile can only approve a sign-in to itself",
		// who may open a Family from a phone, and a TV that asks for one profile
		"Детский профиль не может открыть «Семью»":                                              "A kid profile cannot open a Family",
		"У «%s» есть пароль. Задайте пароль своему профилю, чтобы открывать «Семью» с телефона": "“%s” has a password. Set a password for your profile to open the Family from a phone",
		"Подтвердить вход в «%s» может участник «Семьи» или администратор":                      "Only a Family member or an administrator can approve a sign-in to “%s”",
		"Подтвердить вход в «%s» может только «%s» или администратор":                           "Only “%s” or an administrator can approve a sign-in to “%s”",
		"У «%s» нет пароля — подтвердите вход на телефоне":                                      "“%s” has no password. Confirm the sign-in on a phone",
		"Телевизор ждёт вход в «%s»":                                                            "The TV is waiting for a sign-in to “%s”",
	})
}
