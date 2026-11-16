# UNCENSORED-WAVE: ARCHITECTURE & DATA CONTRACTS (v1.0)

Этот документ является единым источником правды для всех модулей и ИИ-агентов проекта.
Любые изменения форматов JSON, схемы SQLite или сигнатур в `internal/domain` запрещены без обновления этого файла.

---

## 1. Правила изоляции для мультиагентной разработки

1. Пакет `internal/domain` находится в режиме READ-ONLY для всех воркер-агентов.
2. Каждый агент работает строго в пределах своего пакета:
   - Agent-Store: `internal/store` (SQLite, миграции, транзакции)
   - Agent-Resolver: `internal/resolver` (каталоги метаданных, парсеры Hitmos/SoundCloud/yt-dlp, антицензурный скоринг, ffmpeg)
   - Agent-Embedder: `internal/embedder` (скачивание 30с превью, спектрограмма, ONNX Runtime инференс в 512-d вектор)
   - Agent-Recommender: `internal/recommender` (K-Means на 5 кластеров, расчет весов с временным затуханием, сборщик Микса Дня)
   - Agent-GDrive: `internal/gdrive` (Google Drive API v3, синхронизация манифестов, чтение/очистка очередей JSONL)
   - Agent-Bridge: `internal/subsonic` и `cmd/mobilebridge` (эмуляция Subsonic API поверх Google Drive для плеера Tempus и ПК)
3. Межмодульное взаимодействие идет исключительно через интерфейсы из `internal/domain/ports.go`.

---

## 2. Идентификаторы и форматы данных

### 2.1. Детерминированный Track ID
`track_id` вычисляется детерминированно по формуле:
`hex(sha256(lowercase(trim(artist)) + "::" + lowercase(trim(title))))[0:16]`
Пример: `"mf doom::coffin nails"` -> `a1b2c3d4e5f60718`.

### 2.2. Формат аудиофайлов в облаке
- Контейнер и кодек: Ogg Opus (`.opus`)
- Битрейт: 160 kbps VBR, 48000 Hz, Stereo
- Команда транскодирования:
  `ffmpeg -nostdin -y -i input.ext -map 0:a:0 -c:a libopus -b:a 160k -vbr on -compression_level 10 output.opus`

### 2.3. Бинарный формат аудио-эмбеддингов (512-d Vector)
- Размерность: 512 чисел типа `float32` (IEEE 754)
- Порядок байт: `LittleEndian`
- Размер BLOB в SQLite: ровно 2048 байт (`512 * 4`)
- Нормализация: каждый вектор ОБЯЗАН быть L2-нормализован (`||v|| = 1.0`) перед сохранением в БД. Благодаря этому косинусное сходство двух векторов вычисляется как обычное скалярное произведение (`dot product`).

---

## 3. Структура папок на Google Drive

Корневая директория сервиса на Google Drive: `/music_service/`

    /music_service/
    ├── audio/
    │   └── {track_id}.opus
    ├── covers/
    │   └── {track_id}.jpg
    ├── state/
    │   ├── catalog_manifest.json
    │   └── daily_mix.json
    └── queue/
        ├── events_{device_id}.jsonl
        └── wanted_{device_id}.jsonl

---

## 4. JSON-контракты облачной синхронизации

### 4.1. `state/catalog_manifest.json`
Полный индекс доступной медиатеки в облаке. Обновляется ПК-воркером атомарно (через обновление содержимого файла по `fileId` в Google Drive).

    {
      "schema_version": 1,
      "generated_at": "2026-11-15T08:00:00Z",
      "total_tracks": 1,
      "tracks": [
        {
          "id": "a1b2c3d4e5f60718",
          "title": "Тема",
          "artist": "Исполнитель",
          "album": "Название альбома",
          "duration_sec": 214,
          "is_explicit": true,
          "uncensored_confidence": 0.92,
          "source_provider": "hitmos",
          "gdrive_file_id": "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
          "gdrive_cover_id": "1CyiNWt1YSB6oGNeLwCeCakhnVVrqumct85PhwF3vqnt",
          "file_size_bytes": 4285120,
          "added_at": "2026-11-14T19:20:00Z"
        }
      ],
      "playlists": [
        {
          "id": "pl_favorites",
          "name": "Liked Tracks",
          "track_ids": ["a1b2c3d4e5f60718"],
          "updated_at": "2026-11-15T08:00:00Z"
        }
      ]
    }

### 4.2. `state/daily_mix.json`
Сформированный на ПК плейлист рекомендаций на день (целевая пропорция: 40% знакомых треков, 60% новых кандидатов, отсортированных по плавности перехода между векторами).

    {
      "schema_version": 1,
      "mix_id": "mix_2026_11_15",
      "generated_at": "2026-11-15T08:05:00Z",
      "familiar_ratio": 0.40,
      "entries": [
        {
          "position": 1,
          "track_id": "a1b2c3d4e5f60718",
          "gdrive_file_id": "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
          "matched_cluster_id": 2,
          "similarity_score": 0.87,
          "is_discovery": false,
          "reason": "cluster_2_core_favorite"
        }
      ]
    }

### 4.3. `queue/events_{device_id}.jsonl`
Формат JSON Lines (одна строка — одно событие). Клиент (телефон или ПК) дописывает события локально и выгружает файл в папку `queue/`. ПК-воркер при старте скачивает все файлы `events_*.jsonl`, импортирует записи в SQLite (идемпотентно по `event_id`) и удаляет обработанные файлы из `queue/`.

Допустимые значения `event_type` и базовые веса:
- `full_listen` (+2.0) — прослушано более 80% длительности трека
- `like` (+1.0) — явный лайк пользователя
- `early_skip` (-1.0) — переключение трека до 30-й секунды
- `dislike` (-5.0) — явный дизлайк и перманентный бан трека

Пример строки в `events_pixel8.jsonl`:

    {"event_id":"550e8400-e29b-41d4-a716-446655440000","device_id":"android_main","track_id":"a1b2c3d4e5f60718","event_type":"full_listen","listened_sec":210,"occurred_at":"2026-11-15T14:32:10Z"}

### 4.4. `queue/wanted_{device_id}.jsonl`
Очередь заказов на скачивание треков без цензуры, отправленных с телефона, когда домашний ПК выключен. При следующем включении ПК резолвер находит эти треки, прогоняет через антицензурный фильтр, заливает `.opus` на Google Drive и обновляет `catalog_manifest.json`.

Пример строки в `wanted_pixel8.jsonl`:

    {"request_id":"req_99102","device_id":"android_main","artist":"Исполнитель","title":"Название трека","album":"Опционально","require_uncensored":true,"requested_at":"2026-11-15T15:10:00Z"}

---

## 5. Правила антицензурного скоринга (`uncensored_confidence`)

Каждый найденный аудио-кандидат оценивается в диапазоне `[0.0 .. 1.0]`:
1. Базовый вес источника: `0.30`
2. Дата публикации/дампа файла строго до `2026-03-01` (до волны цензурирования каталогов): `+0.35`
3. Наличие маркеров `uncensored`, `без цензуры`, `original`, `explicit`, `dirty` в названии или тегах: `+0.25`
4. Отклонение длительности от эталона из каталога не более 3 секунд: `+0.20` (при отклонении свыше 12 секунд: `-0.50`)
5. Наличие стоп-слов `clean`, `radio edit`, `censored`, `mute`, `edited`: `-0.80`

Кандидат с максимальным баллом (но не ниже порога `0.50`) выбирается для скачивания и транскодирования.