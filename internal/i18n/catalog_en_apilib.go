package i18n

// Keys of the library API (internal/api: home and section shelves, cards,
// badges, playback, books, comics, music, images, devices).
func init() {
	Register(EN, map[string]string{
		// «Адрес сервера» (settings_handlers.go)
		"Адрес сервера — ссылка вида https://media.example.org": "The server address is a link like https://media.example.org",

		// «Внешние сервисы» (external_settings.go)
		"Неизвестный внешний сервис": "Unknown external service",

		// shelves
		"shelf" + ctxSep + "Продолжить": "Continue Watching",
		"Слушали недавно":               "Recently Played",
		"Семья смотрит":                 "Family Is Watching",
		"С%d, Э%d":                      "S%d, E%d",
		"%d мин":                        "%d min",
		"%d ч":                          "%d h",
		"%d ч %d мин":                   "%d h %d min",
		"Читаю сейчас":                  "Currently Reading",
		"Недавно добавленные фильмы": "Recently Added Movies",
		"Новые серии":                "New Episodes",
		"Хочу посмотреть":            "Want to Watch",
		"Хочу прочитать":             "Want to Read",
		"Недавно добавленные":        "Recently Added",
		"Аудиокниги":                 "Audiobooks",
		"Манга и комиксы":            "Manga & Comics",
		"Прочитано":                  "Finished",
		"Артисты":                    "Artists",
		"Плейлисты":                  "Playlists",

		// card subtitles and badges
		"Спецвыпуск %d":      "Special %d",
		"Сезон %d, серия %d": "Season %d, Episode %d",
		"Звук %s":            "Audio %s",
		"Субтитры %s":        "Subtitles %s",
		"%d бит":             "%d-bit",
		"%s кГц":             "%s kHz",
		"%d кбит/с":          "%d kbps",

		// errors
		"Что-то пошло не так":                                                                           "Something went wrong",
		"Отправка на Kindle не настроена":                                                               "Send to Kindle isn’t set up",
		"У этой книги нет формата, который принимает Kindle":                                            "This book has no format Kindle takes",
		"Книга больше 50 МБ — Kindle такую не примет":                                                   "The book is over 50 MB; Kindle won’t take it",
		"Книга больше, чем принимает почтовый сервер":                                                   "The book is larger than the mail server takes",
		"Не удалось прочитать файл книги":                                                               "Couldn’t read the book file",
		"Почтовый сервер не принял логин или пароль — проверьте настройки":                              "The mail server refused the login or password; check the settings",
		"Почтовый сервер не принял адрес отправителя или Kindle":                                        "The mail server refused the sender or Kindle address",
		"Почтовый сервер не поддерживает шифрование — такой сервер не используем":                       "The mail server has no encryption, so it can’t be used",
		"Не удалось отправить книгу, попробуйте ещё раз":                                                "Couldn’t send the book; try again",
		"Укажите адрес почтового сервера, например smtp.gmail.com":                                      "Enter the mail server’s address, such as smtp.gmail.com",
		"Порт почтового сервера — число от 1 до 65535":                                                  "The mail server port is a number from 1 to 65535",
		"Логин и пароль почты не могут содержать перевод строки":                                        "The mail login and password can’t contain a line break",
		"Укажите адрес отправителя, например name@gmail.com":                                            "Enter the sender’s address, such as name@gmail.com",
		"Адрес Kindle заканчивается на @kindle.com":                                                     "A Kindle address ends in @kindle.com",
		"Загрузка книг недоступна на этом сервере":                                                      "Book upload isn’t available on this server",
		"Книга больше 512 МБ":                                                                           "The book is over 512 MB",
		"Не удалось прочитать загружаемый файл":                                                         "Couldn’t read the uploaded file",
		"Это не книга: подойдут EPUB, FB2, MOBI, AZW3 и PDF":                                            "Not a book: EPUB, FB2, MOBI, AZW3 and PDF work",
		"На сервере не хватает места":                                                                   "The server is out of space",
		"Не удалось сохранить книгу":                                                                    "Couldn’t save the book",
		"Адрес отправителя — это ваша почта. Адрес Kindle указывается в профиле читателя":               "The sender address is your own mail. The Kindle address goes in the reader’s profile",
		"Почтовый сервер заблокировал письмо как небезопасное: дело в содержимом файла, а не в размере": "The mail server blocked the message as unsafe: the problem is the file’s content, not its size",
		"Без названия":   "Untitled",
		"Примечания":     "Notes",
		"Не найдено":     "Not found",
		"Неверный id":    "Invalid id",
		"Файл не найден": "File not found",
		// scrub previews (trickplay_handlers.go)
		"Превью для перемотки ещё не готовы": "Scrub previews are not ready yet",
		"Место для превью — от 1 до 1000 ГБ": "Preview space is 1 to 1000 GB",

		"Усиление речи — от 0 до 12 дБ, остального звука — от −20 до 0 дБ": "Speech gain is 0 to 12 dB, the other sound −20 to 0 dB",

		"Неверные настройки звука и субтитров":       "Invalid audio and subtitle settings",
		"Неверный выбор дорожки":                     "Invalid track choice",
		"Файл пропал с диска":                        "The file is missing from the disk",
		"Неизвестный раздел":                         "Unknown section",
		"Неизвестная сортировка":                     "Unknown sort order",
		"Неизвестная медиатека":                      "Unknown library",
		"Детский профиль видит общую медиатеку":      "A kid's profile sees the shared library",
		"Неизвестный источник":                       "Unknown source",
		"Неизвестное качество":                       "Unknown quality",
		"Неверная позиция":                           "Invalid position",
		"Неверное время записи":                      "Invalid timestamp",
		"Неверный идентификатор IMDb":                "Invalid IMDb id",
		"Не передана позиция":                        "No position given",
		"Слишком длинная позиция":                    "The position is too long",
		"Прогресс для этого элемента не сохраняется": "Progress isn’t saved for this item",
		"Это нельзя добавить в список":               "This can’t be added to the list",
		"Обновление медиатеки недоступно":            "Library refresh isn’t available",
		"Картинка не найдена":                        "Image not found",
		"Картинка ещё не готова":                     "Image not ready yet",
		"Нужно войти":                                "Sign in required",
		"Перекодирование недоступно":                 "Transcoding isn’t available",

		// playback
		"Этот профиль уже смотрит видео на другом устройстве. Закройте один из просмотров и попробуйте снова.": "This profile is already watching on another device. Close one of them and try again.",
		"Сервер сейчас занят другими просмотрами. Попробуйте чуть позже.":                                      "The server is busy with other streams. Try again a little later.",
		"На диске не хватает места, чтобы подготовить видео.":                                                  "There isn’t enough disk space to prepare the video.",
		"Это папка, откройте том в читалке":                                                                    "This is a folder. Open the volume in the reader.",
		"Сеанс не найден":          "Session not found",
		"Видео ещё готовится":      "The video is still being prepared",
		"Этот фрагмент уже удалён": "This segment has already been removed",
		"Неверный номер субтитров": "Invalid subtitle number",
		"Субтитры не найдены":      "Subtitles not found",
		"Эти субтитры — картинки, их можно только вшить в видео": "These subtitles are images — they can only be burned into the video",
		"Субтитры ещё готовятся":                                 "The subtitles are still being prepared",

		// device copies and devices
		"Копия не найдена":    "Copy not found",
		"Копия ещё готовится": "The copy is still being prepared",
		"Слишком много копий в очереди. Дождитесь готовых.": "Too many copies in the queue. Wait for the ones in progress to finish.",
		"На сервере не хватает места для копии":             "There isn’t enough space on the server for the copy",
		"Не указано устройство":                             "No device given",
		"Устройство не найдено":                             "Device not found",
		"Только для приложения Antresol":                    "Only for the Antresol app",

		// comics
		"Это не том манги или комикса": "This isn’t a manga or comic volume",
		"Не удалось открыть том":       "Couldn’t open the volume",
		"Страница не найдена":          "Page not found",
		"Страница повреждена":          "The page is damaged",
		"Не удалось открыть страницу":  "Couldn’t open the page",

		// music
		"Файлы альбома не найдены": "Album files not found",
		"Текста нет":               "No lyrics",
		"Сервис текстов песен не отвечает. Попробуйте позже": "The lyrics service isn’t responding. Try again later.",
		"Это не песня":                 "This isn’t a song",
		"Песня не найдена":             "Song not found",
		"Введите название плейлиста":   "Enter a playlist name",
		"Слишком много песен":          "Too many songs",
		"Плейлист не найден":           "Playlist not found",
		"Неверная позиция в плейлисте": "Invalid position in the playlist",
		"В избранное добавляются только песни, альбомы и артисты": "Only songs, albums and artists can be added to Favorites",
		// annotations (bookmarks, highlights, notes)
		"Неверный идентификатор заметки":            "Invalid annotation id",
		"Неверный цвет выделения":                   "Invalid highlight color",
		"Неверный вид заметки":                      "Invalid annotation kind",
		"Слишком длинная заметка":                   "The note is too long",
		"Заметки для этого элемента не сохраняются": "This item can’t have bookmarks or notes",
		"Здесь можно ставить только закладки":       "Only bookmarks can be added here",
		"Выделения и заметки":                       "Highlights and Notes",
		"Закладки":                                  "Bookmarks",
		"Заметок пока нет.":                         "No highlights or notes yet.",
		"Слишком много заметок в этой книге":        "Too many bookmarks and notes in this book",
	})
	RegisterPlural(EN, "том", "тома", "томов", "volume", "volumes")
	RegisterPlural(EN, "песня", "песни", "песен", "song", "songs")
}
