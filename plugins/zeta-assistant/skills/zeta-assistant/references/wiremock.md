# WireMock 3.13.2 в Zeta

Практические правила для диагностики и адресных изменений mappings. Возможности native WireMock не означают доступность соответствующего Admin API через Zeta MCP. Используй только инструменты, реально предоставленные подключением.

Документация WireMock 3.x обновляется; здесь рассматривается версия **3.13.2**, указанная в [сборке Zeta][zeta-pom]. Ссылки на исходники Zeta закреплены за исследованной ревизией `e2a972a`; доступ к репозиторию не является условием работы агента.

## 1. Unmatched и near misses

**WireMock.** HTTP 404 не доказывает unmatched: такой ответ может вернуть подходящий stub. Near miss — кандидат, близкий по request pattern; близость не доказывает, что именно его следует исправить. См. [диагностику near misses][wm-verifying].

**Zeta.** Начинай с `matched` в журнале. `journal_get` принимает UUID события, а не mapping. Для unmatched доступны детали запроса и проверенный либо замаскированный diff; это не структурированный список native near misses. Отдельного MCP-инструмента near misses нет. Запрос и diff могут содержать скрытые данные — их нельзя восстанавливать догадками. Источник: [ZetaJournal.detail/summary/response][zeta-journal].

Сравни method, URL/path/query, headers и body matchers, затем условия native state и пересечения кандидатов. Назови конкретное невыполненное условие либо недостающие данные. Похожий URL недостаточен для выбора mapping. Исторический `mapping.definition` доступен для matched-события; перед редактированием читай текущий файл. `mapping.file.available` подтверждает доступность файла, а не совпадение его содержимого с исторической версией.

## 2. Выбор request matchers для REST и SOAP

**WireMock.** Выбирай условие по контракту сервиса и наблюдаемому запросу. Не ослабляй matcher только ради устранения unmatched. См. [Request Matching][wm-matching].

| Нужно проверить | Выбор и ограничение |
|---|---|
| Полный URL с query | `url` / `urlPattern`; точная строка включает query |
| Путь и параметры независимо | `urlPath` / `urlPathPattern` + `queryParameters`; порядок параметров не задаётся строкой URL |
| Заголовок | Проверяй существенное значение; учитывай фактические параметры `Content-Type` |
| JSON целиком | `equalToJson`; `ignoreArrayOrder` и `ignoreExtraElements` включай только по требованиям |
| Поле JSON | `matchesJsonPath` с условием значения; простой `$.status` проверяет наличие подходящего результата, а не ожидаемый статус |
| XML/SOAP | `equalToXml` для документа или `matchesXPath` для адресного условия; namespaces задавай через URI |

Три примера ниже — native WireMock JSON с условными путями и ответами, не готовые контракты сервисов.

Путь и query отдельно — `GET /orders?status=READY`:

```json
{
  "request": {
    "method": "GET",
    "urlPath": "/orders",
    "queryParameters": {"status": {"equalTo": "READY"}}
  },
  "response": {"status": 200}
}
```

Значение JSONPath — строка `status` должна быть `READY`:

```json
{
  "request": {
    "method": "POST",
    "urlPath": "/orders",
    "bodyPatterns": [
      {"matchesJsonPath": {"expression": "$.status", "equalTo": "READY"}}
    ]
  },
  "response": {"status": 201}
}
```

XPath с namespaces — SOAP Envelope и операция в заданных URI:

```json
{
  "request": {
    "method": "POST",
    "urlPath": "/soap/orders",
    "bodyPatterns": [{
      "matchesXPath": "/s:Envelope/s:Body/o:GetOrder/o:id[.='42']",
      "xPathNamespaces": {
        "s": "http://schemas.xmlsoap.org/soap/envelope/",
        "o": "urn:example:orders"
      }
    }]
  },
  "response": {"status": 200}
}
```

Префиксы XPath сопоставляются URI, а не буквальным префиксам входного XML. Для SOAP отдельно установи версию, `Content-Type` и передачу action по контракту; пример не задаёт эти проверки. Не заменяй XML-проверки поиском подстроки. Источники: [JSONPath][wm-jsonpath], [XPath][wm-xpath].

**Zeta.** Нативные условия передаются в mapping; Zeta не выбирает их за агента. Маскированное тело журнала не является достоверным образцом для нового matcher.

## 3. Пересечения mappings, priority и native scenario states

**WireMock.** Меньшее число `priority` имеет преимущество; по умолчанию — `5`. При равном priority среди подходящих mappings выбирается последний добавленный. Автоматического предпочтения более специфичного matcher нет. Проверяй также широкие fallback-правила; не рассчитывай на порядок файлов и не меняй priority всех mappings ради одного запроса. Источники: [Stub priority][wm-priority], [порядок выбора в 3.13.2][wm-order].

Поля native-сценария работают вместе:

- `scenarioName` объединяет mappings с общим состоянием по одному имени; это не отдельное состояние для каждого клиента.
- `requiredScenarioState` — дополнительное условие выбора mapping. Без него состояние не ограничивает выбор.
- `newScenarioState` — состояние после обслуживания выбранного mapping. Без него перехода нет. Начальное состояние — `Started`.

Источники: [Stateful Behaviour][wm-states], [AbstractScenarios 3.13.2](https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/stubbing/AbstractScenarios.java).

**Пример `Started → Confirmed`.** Ниже три отдельных mapping-файла с условным контрактом; в Zeta каждый файл содержит один объект, без общей обёртки `mappings`. UUID опущены для краткости; правила идентичности — в разделе 4.

Чтение до подтверждения:

```json
{
  "scenarioName": "Order confirmation",
  "requiredScenarioState": "Started",
  "request": {"method": "GET", "urlPath": "/orders/42"},
  "response": {"status": 200, "body": "Pending"}
}
```

Запрос, выполняющий переход:

```json
{
  "scenarioName": "Order confirmation",
  "requiredScenarioState": "Started",
  "newScenarioState": "Confirmed",
  "request": {"method": "POST", "urlPath": "/orders/42/confirm"},
  "response": {"status": 204}
}
```

Тот же запрос чтения после подтверждения:

```json
{
  "scenarioName": "Order confirmation",
  "requiredScenarioState": "Confirmed",
  "request": {"method": "GET", "urlPath": "/orders/42"},
  "response": {"status": 200, "body": "Confirmed"}
}
```

При достоверно установленном `Started`, отсутствии конкурирующих mappings и посторонних запросов последовательность такая: `GET /orders/42 → Pending`, `POST /orders/42/confirm → 204`, затем `GET /orders/42 → Confirmed`. Два GET-mapping здесь не конкурируют: у них разные обязательные состояния.

**Проверка достижимости и конфликтов.** Для загруженного набора собери mappings с тем же `scenarioName` и проследи переходы от `Started`: требуемое состояние → новое состояние, с запросом на каждом ребре. Проверь точное написание имён, входящие переходы к нужным состояниям и выполнимость request matchers. Упоминание состояния в JSON или `possibleStates` не доказывает достижимость: список строится из объявленных полей ([Scenario 3.13.2](https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/stubbing/Scenario.java)).

Для каждого шага проверь mappings, подходящие в том же состоянии, включая правила без state-условия и fallback. Победитель по priority/порядку может вернуть другой ответ или перехватить запрос перехода. Случайное совпадение `scenarioName` связывает состояния разных групп mappings; параллельные клиенты также используют это общее состояние. Проверка графа описывает возможное поведение, а не доказывает фактически пройденные переходы.

**Управление в native WireMock.** Это возможности Admin API, а не команды для вызова через Zeta MCP ([документация][wm-states]):

| Операция | Native HTTP API |
|---|---|
| Прочитать состояния сценариев | `GET /__admin/scenarios` |
| Сбросить все в `Started` | `POST /__admin/scenarios/reset` без тела |
| Сбросить один в `Started` | `PUT /__admin/scenarios/{name}/state` без тела |
| Установить состояние одного | Тот же `PUT` с `{"state":"Confirmed"}`; состояние должно поддерживаться сценарием |

**Zeta.** Сценарий-каталог выбирает набор файлов для runtime; внутри него могут быть несколько native-сценариев с разными `scenarioName`. `scenarios_list` показывает каталоги и `activeScenario`, а не native states. В текущем MCP нет ни одной из четырёх операций таблицы. Доступные `scenario_activate`/`scenario_stop` управляют набором mappings; активация очищает runtime и журнал, а не выполняет адресный native reset. Запись mapping меняет определение, но не является командой установки текущего состояния. Источники: `cmd/zeta-mcp/main.go` (регистрация инструментов), [ZetaService.activate/stop/saveScenarioFile][zeta-service].

**Повторное прохождение в Zeta.** Повторная активация того же сценария останавливает предыдущий runtime, сбрасывает native scenario states, очищает журнал и заново загружает mappings. После успешной загрузки native-сценарии инициализируются в `Started`, что позволяет пользователю пройти сценарий снова; история предыдущего прохождения теряется. Агент не должен выполнять такую повторную активацию ради сброса без запроса пользователя. Отдельной операции сброса native states через Zeta MCP пока нет. Источники: [ZetaService.activate/stop/clear][zeta-service], [WireMockApp.resetMappings](https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/core/WireMockApp.java#L357), [AbstractStubMappings.reset](https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/stubbing/AbstractStubMappings.java#L206).

Если прочитать native state нельзя, укажи «текущее состояние неизвестно». Не выводи его из `activeScenario`, сохранённого JSON или одного исторического события: другие запросы и административные действия могли его изменить. Не обещай replay через MCP, не обходи MCP прямым Admin API и не активируй сценарий ради сброса без запроса пользователя.

## 4. UUID и идентичность mappings

**WireMock.** UUID идентифицирует mapping; имя файла и UUID события журнала его не заменяют. При отсутствии ID native parser генерирует UUID. Источник: [StubMapping 3.13.2][wm-stub].

**Zeta.** При правке сохраняй существующий ID. Активация отклоняет повторяющиеся effective UUID; конфликтующие алиасы `id` и `uuid` также запрещены. Для уже установленного файла активного сценария явная смена UUID отклоняется; если ID опущен, сохраняется установленный runtime UUID. Источники: [WireMockMappingPreparer.prepare/prepareMappings][zeta-preparer], [ZetaService.identify][zeta-service].

Сгенерированный ID не записывается обратно в исходный файл. Если в файле нет ID, не считай его стабильным после новой активации. Для явно запрошенной независимой копии нужен собственный UUID; не сохраняй UUID источника и не меняй его у источника. Новый UUID сам по себе не устраняет пересечение условий запросов.

## 5. Response-файлы, bodyFileName и templating

**WireMock.** `bodyFileName` — путь относительно `__files`, без начального `/`. Для текстовых файлов используется UTF-8. Сохраняй выбранный способ задания ответа: inline body и файловая ссылка не взаимозаменяемы без причины. См. [Response body][wm-body].

**Zeta.** Читай зависимость через `file_read(area="responses", path=...)`; не добавляй к пути каталог сценария или `__files`. Проверь, что response-область выбранного развёртывания действительно соответствует WireMock `__files`: одного имени `ZETA_RESPONSES_ROOT` для этого недостаточно. Успешный разбор mapping не проверяет существование `bodyFileName`. Источники: [WireMockMappingPreparer][zeta-preparer], [ResponseWorkspace][zeta-responses].

Response-файл может использоваться несколькими mappings. Перед его изменением установи затрагиваемые ссылки в согласованной области; если полнота поиска неизвестна, не объявляй изменение изолированным. Переименование/удаление response-файла не исправляет `bodyFileName` автоматически: [ResponseWorkspace.renameResponseObject/deleteResponseObject][zeta-responses].

**WireMock / конфигурация хоста.** Наличие `{{…}}` не доказывает включённый templating. Учитывай `response-template`, глобальный режим и фактическую конфигурацию. Сохраняй существующие `transformers` и параметры; не меняй запуск сервера ради правки mapping. Если шаблонизируется `bodyFileName`, буквальная строка не обязательно является именем одного файла. См. [Response Templating][wm-templating].

## 6. Создание, изменение и подтверждение результата

- До записи установи хост, целевой сценарий, текущий mapping и зависимости; проверь кандидатов с пересекающимися условиями. Ожидаемое поведение бери из применимого контракта или явно заданного требования, а не из одного near miss. Не удаляй поля вне объёма правки.
- **Активный сценарий:** сохранение mapping автоматически добавляет/редактирует его в runtime. **Неактивный:** файл сохраняется без применения. Проверяй `saved` и `mappingUpdated`; это разные подтверждения. Источник: [ZetaService.saveScenarioFile][zeta-service].
- Активация Zeta очищает предыдущий runtime и журнал до загрузки mappings. Это изменяющее действие, а не способ проверить JSON; не запускай activate/stop или очистку журнала без соответствующего запроса. Источник: [ZetaService.activate/stop][zeta-service].
- Ошибка применения может возникнуть после сохранения файла; Zeta также может очистить runtime при обработке ошибки. Учитывай фактические partial flags и state из ответа. При частичном результате или `unknown` останови дальнейшие изменения: без автоматического retry, rollback, stop или повторной активации. Источник: [ZetaService.afterFailure][zeta-service].
- Разделяй «файл прочитан», «файл сохранён», «runtime обновлён» и «новый запрос обслужен ожидаемо». В Zeta MCP нет replay-инструмента: не обещай отправить тестовый запрос через него. Только новое наблюдение запроса/ответа подтверждает обслуживание; повторное чтение JSON этого не доказывает.

[wm-verifying]: https://wiremock.org/docs/verifying/#near-misses
[wm-matching]: https://wiremock.org/docs/request-matching/
[wm-jsonpath]: https://wiremock.org/docs/request-matching/#json-path
[wm-xpath]: https://wiremock.org/docs/request-matching/#xpath
[wm-priority]: https://wiremock.org/docs/stubbing/#stub-priority
[wm-order]: https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/stubbing/SortedConcurrentMappingSet.java
[wm-states]: https://wiremock.org/docs/stateful-behaviour/
[wm-stub]: https://github.com/wiremock/wiremock/blob/3.13.2/src/main/java/com/github/tomakehurst/wiremock/stubbing/StubMapping.java
[wm-body]: https://wiremock.org/docs/stubbing/#specifying-the-response-body
[wm-templating]: https://wiremock.org/docs/response-templating/
[zeta-pom]: https://github.com/feedrev/mock/blob/e2a972a8e44a32bf83017382196a643f73526dfe/backend/extension/pom.xml#L16
[zeta-journal]: https://github.com/feedrev/mock/blob/e2a972a8e44a32bf83017382196a643f73526dfe/backend/extension/src/main/java/local/zeta/runtime/ZetaJournal.java#L102
[zeta-service]: https://github.com/feedrev/mock/blob/e2a972a8e44a32bf83017382196a643f73526dfe/backend/extension/src/main/java/local/zeta/runtime/ZetaService.java#L46
[zeta-preparer]: https://github.com/feedrev/mock/blob/e2a972a8e44a32bf83017382196a643f73526dfe/backend/extension/src/main/java/local/zeta/wiremock/mapping/WireMockMappingPreparer.java#L11
[zeta-responses]: https://github.com/feedrev/mock/blob/e2a972a8e44a32bf83017382196a643f73526dfe/backend/extension/src/main/java/local/zeta/workspace/ResponseWorkspace.java#L27
