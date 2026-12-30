# Antresol

**Домашний медиасервер для фильмов, сериалов, музыки, аудиокниг, книг и
комиксов, которые у вас уже есть.** Укажите ему свои папки, откройте его в
браузере, и у всей семьи будет одна медиатека с профилями, прогрессом,
который переходит с устройства на устройство, и плеером, который работает и
дома, и вне дома.

[English](README.md) · [Сайт](https://antresol-app.github.io/antresol/ru/)

![Главный экран: полки фильмов и сериалов](docs/images/home.png)

> **Честно о проекте.** Antresol поддерживает один человек с помощью ИИ.
> Никакого контента проект не предоставляет: Antresol играет только файлы из
> ваших собственных папок и подбирает к ним описания и обложки. Добавляйте
> только то, на что у вас есть права. Исходный код сервера,
> веб-интерфейса и приложений открыт (см. [Лицензия](#лицензия)).

## Что он умеет

- **Фильмы и сериалы** с постерами, описаниями, актёрами и сезонами. Играет
  в браузере: исходный файл, если браузер его понимает, иначе ремукс или
  перекодирование, с аппаратным декодированием, где его умеет ffmpeg хоста
  (Intel Quick Sync, VA-API, NVIDIA, VideoToolbox). Звуковые дорожки, субтитры, пропуск
  заставки и титров, ограничение качества для зрителей вне дома.
- **Музыка**: альбомы, исполнители, плейлисты, CUE-образы, синхронный текст,
  почти бесшовное воспроизведение, выравнивание громкости. Subsonic API для
  музыкальных приложений.
- **Книги, аудиокниги, манга и комиксы**: читалка EPUB, FB2 и PDF с
  выделениями и заметками, плеер аудиокниг с главами и таймером сна,
  читалка комиксов с чтением справа налево. OPDS-каталог для приложений-читалок.
- **Профили** для всей семьи: пароли, детские профили, которые видят только
  разрешённое, экранное время.
- **Офлайн**: альбом, книгу или том можно сохранить на устройство из
  веб-приложения и открыть без связи; позиции дойдут до сервера, когда связь
  вернётся.
- **Метаданные** из TMDB, MusicBrainz, Cover Art Archive и Open Library.
  Каждый источник можно выключить.
- Интерфейс на русском и английском.
- Один самодостаточный бинарь на Go со встроенным веб-интерфейсом, база
  SQLite, других сервисов не нужно.

<p>
  <img src="docs/images/title.png" alt="Страница фильма" width="49%">
  <img src="docs/images/music.png" alt="Альбом" width="49%">
</p>
<p>
  <img src="docs/images/books.png" alt="Полка книг" width="49%">
  <img src="docs/images/profiles.png" alt="Выбор профиля" width="49%">
</p>
<p><img src="docs/images/phone.png" alt="Главный экран на телефоне, 375 px" width="200"></p>

## Быстрый старт

Нужен Linux-хост с Docker и Compose и медиатека в одной папке
(`movies/`, `series/`, `music/`, `books/`…; [как разложить](docs/ru/install.md#папки-медиатеки)).

```sh
mkdir ~/antresol && cd ~/antresol
curl -fsSLO https://raw.githubusercontent.com/antresol-app/antresol/main/compose.yml
curl -fsSL https://raw.githubusercontent.com/antresol-app/antresol/main/.env.example -o .env
nano .env                  # MEDIA_DIR, VAULT_TMDB_KEY, TZ
docker compose up -d
```

Откройте `http://<хост>:8420` и создайте первого администратора. Для
видеокарты раскомментируйте её строки в `compose.yml`
([перекодирование на видеокарте](docs/ru/hardware-transcoding.md)).

Ещё: [документация](https://antresol-app.github.io/antresol/ru/docs.html) (первая
настройка, приложения, [публичный адрес и обратный прокси](docs/ru/public-address.md),
[решение проблем](docs/ru/troubleshooting.md)) · [все настройки](docs/ru/configuration.md) ·
[что нового в версиях](https://github.com/antresol-app/antresol/releases).


## Сборка из исходников

Нужны Go 1.27, Node 22 (см. `.nvmrc`), а также `ffmpeg` и `ffprobe` версии
6.1 или новее в `PATH`. ffmpeg 6.0 и старше не знает
`-readrate_initial_burst`, а его передаёт каждый ремукс и каждое
перекодирование, так что с ним работает только прямое воспроизведение. В
Docker-образе ffmpeg уже новее.

```sh
make build                      # веб-бандл, затем bin/vault со встроенным бандлом
VAULT_DATA_DIR=./data VAULT_MEDIA_ROOT=/srv/media bin/vault
```

`make test` запускает тесты Go, `make test-web` — юнит-тесты веба,
`make e2e` — браузерные тесты (Playwright). `docker build .` собирает образ
сервера. `vault` — кодовое имя проекта: оно осталось в бинаре, переменных
`VAULT_*` и файле базы.

## Приложения

- **iPhone, iPad, Mac и Apple TV**: приложение Antresol, сейчас бета в
  TestFlight. Чтобы получить приглашение, откройте
  [issue](https://github.com/antresol-app/antresol/issues/new) с адресом почты
  вашего Apple ID. Исходный код:
  [antresol-ios](https://github.com/antresol-app/antresol-ios) и
  [antresol-tvos](https://github.com/antresol-app/antresol-tvos).
- **Телефон и телевизор на Android**: одно приложение, сейчас в закрытом
  тестировании Google Play. Вступите в группу
  [antresol-test](https://groups.google.com/g/antresol-test), затем
  [станьте тестировщиком](https://play.google.com/apps/testing/app.antresol.mobile)
  и установите его из Google Play. Исходный код:
  [antresol-android](https://github.com/antresol-app/antresol-android).
- **Музыка**: любой Subsonic-клиент. Создайте пароль для приложений в «Настройки →
  Пароль для приложений» и укажите адрес сервера, имя профиля и этот пароль.
- **Читалки**: любое OPDS-приложение, адрес `<сервер>/opds`, тот же пароль
  для приложений.

## Участие

Мы рады правкам на английском и на русском. Сначала прочтите
[CONTRIBUTING.md](CONTRIBUTING.md): подпись (DCO), что входит в проект,
правила интерфейса и как мы относимся к работе с помощью ИИ. Перед большими
или визуальными изменениями откройте issue. Уязвимости — по
[SECURITY.md](SECURITY.md). Все участники соблюдают
[Кодекс поведения](CODE_OF_CONDUCT.md). Как принимаются решения —
[GOVERNANCE.md](GOVERNANCE.md).

## Лицензия

Antresol Server — свободная программа под лицензией
[GNU Affero General Public License v3.0 или новее](LICENSE)
(`AGPL-3.0-or-later`). Читалка для приложения и переводы
(`web/reader-native.html`, девять файлов в `web/src/reader` и `web/src/i18n`)
распространяются под [Mozilla Public License 2.0](web/src/reader/LICENSE)
(`MPL-2.0`). Точный список — в [LICENSING.md](LICENSING.md), сторонний код —
в [NOTICE](NOTICE) и [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).

Каждый сервер предлагает свой исходный код: на экранах входа и в «Настройки → О
сервере» есть ссылка «Исходный код · AGPL», а `GET /api/about`
отвечает версией, коммитом, лицензией и ссылкой. Сборки релизов ссылаются на
свой тег; сборка из исходников ссылки не показывает, пока вы её не зададите.
Если вашим изменённым сервером пользуются другие, AGPL просит предложить им
ваш исходный код: укажите, где он, в `VAULT_SOURCE_URL` (или соберите с
`make SOURCE_URL=<адрес>`).

Приложения ([iPhone и iPad](https://github.com/antresol-app/antresol-ios),
[Apple TV](https://github.com/antresol-app/antresol-tvos),
[Android](https://github.com/antresol-app/antresol-android)) — под той же
лицензией с дополнительным разрешением распространять их через магазины
приложений.

Название «Antresol» и логотип этими лицензиями не охватываются; см.
[TRADEMARKS.md](TRADEMARKS.md).

Этот продукт использует TMDB API, но не одобрен и не сертифицирован TMDB.
