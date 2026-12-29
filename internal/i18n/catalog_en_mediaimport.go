package i18n

// «Управление → Переезд», the part both editions have (internal/mediaimport):
// Jellyfin, Kavita and Audiobookshelf. Report lines are saved in Russian and
// translated with Localize when served.
func init() {
	Register(EN, map[string]string{
		"Не найден — смонтируйте %s":                                                    "Not found — mount %s",
		"Не удалось прочитать базу %s":                                                  "Couldn’t read the %s database",
		"%s · место внутри EPUB не переносится (только процент)":                        "%s · the place inside EPUB books isn’t moved (only the percentage)",
		"Перенос из %s прервался: что-то пошло не так (подробности в журнале Antresol)": "Moving from %s stopped: something went wrong (details in the Antresol log)",
		"Не удалось создать временную папку переноса — ничего не перенесено":            "Couldn’t create the temporary migration folder — nothing was moved",
		"Профиль не выбран":                                                             "No profile chosen",
		"В Antresol позиция новее":                                                      "The position in Antresol is newer",
		"Уже в Antresol":                                                                "Already in Antresol",
		"Время в источнике в будущем — перенесено без даты":                             "The time in the source is in the future — moved without a date",
		"Уже в «Хочу посмотреть»":                                                       "Already in “Want to Watch”",
		"Нет данных для переноса":                                                       "Nothing to move",
		"В «Хочу посмотреть»":                                                           "To “Want to Watch”",
		"Позиция внутри книги — по проценту":                                            "Position inside the book — by percentage",
		"Нет позиции для переноса":                                                      "No position to move",
		"Не найдено в Antresol: %s (%s)":                                                "Not found in Antresol: %s (%s)",
		"%s не найден":                                                                  "%s not found",
		"%s: не переносятся %s (%s)":                                                    "%s: %s not moved (%s)",
		"Другие отметки":                                                                "Other Marks",
		"подкасты":                                                                      "podcasts",
		"видео":                                                                         "videos",
		"музыка":                                                                        "music",
		"альбомы":                                                                       "albums",
		"артисты":                                                                       "artists",
		"исполнители":                                                                   "artists", // saved by earlier versions
		"клипы":                                                                         "music videos",
		"сезоны":                                                                        "seasons",
		"серии":                                                                         "episodes",
		"сериалы":                                                                       "shows",
		"фильмы":                                                                        "movies",
		"люди":                                                                          "people",
		"коллекции":                                                                     "collections",
		"папки":                                                                         "folders",
		"книги":                                                                         "books",
		"аудиокниги":                                                                    "audiobooks",
		"фото":                                                                          "photos",
		"трейлеры":                                                                      "trailers",
		"ТВ-каналы":                                                                     "TV Channels",
		"Jellyfin: ТВ-каналы не переносятся (%s)":                                       "Jellyfin: TV channels aren’t moved (%s)",
		"Не удалось проверить %s — посмотрите там вручную, что не переносится": "Couldn’t check %s — look there yourself for what isn’t moved",
		// reading Jellyfin, Kavita and Audiobookshelf over their API
		"Не подключён — укажите адрес и ключ ниже (или смонтируйте %s)": "Not connected — enter the address and the key below (or mount %s)",
		"Укажите адрес %s": "Enter the %s address",
		"Адрес %s должен начинаться с http:// или https://":                                      "The %s address must start with http:// or https://",
		"Адрес %s не должен содержать логин, пароль или параметры — их вводят в отдельных полях": "The %s address must not contain a login, a password or parameters — they go in their own fields",
		"Неверный адрес %s": "Invalid %s address",
		"%s перенаправляет на другой адрес — укажите адрес, который открывается без перенаправления": "%s redirects to another address — enter the address that opens without a redirect",
		"К адресу %s подключаться нельзя — укажите адрес %s в локальной сети":                        "Can’t connect to %s — enter the %s address on your local network",
		"%s не отвечает по адресу %s":               "%s doesn’t answer at %s",
		"По адресу %s нет API %s — проверьте адрес": "The address %s has no %s API — check it",
		"%s ответил %d на %s":                       "%s answered %d to %s",
		"Ответ %s слишком большой (больше %d МиБ)":  "The %s answer is too big (over %d MiB)",
		"По адресу %s отвечает не %s":               "What answers at %s isn’t %s",
		"Jellyfin не принял ключ или пароль — API-ключ создают в Jellyfin: «Панель управления → API-ключи»": "Jellyfin didn’t accept the key or the password — create an API key in Jellyfin: “Dashboard → API Keys”",
		"Jellyfin не принял имя пользователя или пароль":                                                    "Jellyfin didn’t accept the user name or the password",
		"Укажите API-ключ Jellyfin или имя пользователя и пароль":                                           "Enter a Jellyfin API key, or a user name and a password",
		"Kavita не принял API-ключ — он в Kavita: «Настройки → Учётная запись → API-ключ»":                  "Kavita didn’t accept the API key — find it in Kavita: “Settings → Account → API Key”",
		"Укажите API-ключ %s": "Enter the %s API key",
		"Audiobookshelf не принял API-токен — он в Audiobookshelf: «Настройки → Пользователи → пользователь → API-токен» (или «Настройки → API-ключи»)": "Audiobookshelf didn’t accept the API token — find it in Audiobookshelf: “Settings → Users → the user → API Token” (or “Settings → API Keys”)",
		"Укажите API-токен %s": "Enter the %s API token",
		// the answers of /api/migrate*
		"Сначала проверьте, что будет перенесено":           "First check what will be moved",
		"Перенос уже идёт":                                  "A migration is already running",
		"Выберите, что перенести":                           "Choose what to move",
		"Такого профиля в Antresol нет — обновите страницу": "There’s no such profile in Antresol — reload the page",
		"Отчёт не найден":                                   "Report not found",
	})
	RegisterPlural(EN, "пользователь", "пользователя", "пользователей", "user", "users")
	RegisterPlural(EN, "отметка", "отметки", "отметок", "mark", "marks")
	RegisterPlural(EN, "канал", "канала", "каналов", "channel", "channels")
}
