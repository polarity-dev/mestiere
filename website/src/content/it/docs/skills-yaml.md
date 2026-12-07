---
title: Riferimento skills.yaml
seoTitle: Riferimento skills.yaml per i progetti mestiere
nav: skills.yaml
description: Riferimento per skills.yaml, il file di progetto di mestiere che elenca agenti, registry, namespace e skill installati, esclusioni e il lock.
order: 3
---

`skills.yaml` sta nella root del progetto. Un solo file contiene sia quello che hai chiesto sia quello che è stato risolto. Le [skill globali](/docs/global-skills/) usano lo stesso formato in `~/.config/mestiere/skills.yaml`.

## Esempio {#example}

```yaml
version: 1
agents:
  - claude
  - kiro
registries:
  polarity:
    url: git@github.com:your-org/skills.git
    ref: main                     # branch, tag o commit; di default il branch di default del registry
    install:
      - frontend                  # intero namespace
      - backend/db-migrations     # singola skill
    exclude:
      - frontend/legacy-forms     # salta una skill di un namespace installato
    lock: # scritto da mestiere
      frontend-forms:
        path: skills/frontend/frontend-forms
        commit: 3f2a9c1e...
        tree: 9be1d07a...
```

## Chiavi {#keys}

| Chiave | Modificata da | Significato |
|---|---|---|
| `version` | mestiere | Versione del formato del file. Sempre `1`. |
| `agents` | te | Agenti da configurare: `claude`, `kiro`, `cursor`, `codex`, `gemini`, `copilot`, `opencode`. In un progetto ricevono link solo `claude` e `kiro`; gli altri leggono `.agents/skills/`, che è sempre usata. Vedi [Agenti](/docs/agents/#supported-agents). |
| `registries.<name>.url` | te | URL git del registry: SSH, HTTPS o un percorso locale. |
| `registries.<name>.ref` | te | Branch, tag o commit da seguire. Di default è il branch di default del registry. |
| `registries.<name>.layout` | mestiere | `skills` per un repository pubblicato per `npx skills`; assente per un registry di mestiere. Lo scrive una sola volta `registry add`. |
| `registries.<name>.path` | mestiere, te | Solo con `layout: skills`. La cartella del registry che contiene le skill (di default `skills`), o una mappa da agenti a cartelle quando gli agenti hanno [copie proprie](/docs/registries/#one-copy-per-agent). Lo scrive una sola volta `registry add`. |
| `registries.<name>.subagents` | mestiere, te | Solo con `layout: skills`. Agenti associati alla cartella del registry che contiene i [subagent](/docs/registries/#subagents) con il nome delle sue skill, come `claude: .claude/agents`. Lo scrive una sola volta `registry add`. |
| `registries.<name>.install` | te | Namespace (`frontend`) e skill (`backend/db-migrations`) da installare. Con `layout: skills`, nomi di skill. |
| `registries.<name>.exclude` | te | Skill di un namespace installato da saltare. Non si usa con `layout: skills`. |
| `registries.<name>.lock` | mestiere | Skill risolte: percorso nel registry, commit e hash del contenuto. Non modificarlo mai. |
| `link` | te | Opzionale. `copy` dà alle cartelle degli agenti delle copie invece dei symlink. |
| `strict` | te | Opzionale. `true` fa fallire `doctor` sulle skill locali senza commit. |

Quando riscrive il file, mestiere conserva i tuoi commenti e l'ordine delle chiavi. Dopo aver modificato a mano `install`, `exclude` o `agents`, esegui `mestiere sync`.

## Strutture dei registry {#registry-layouts}

`registry add` riconosce una sola volta la struttura di un registry e la registra; non la riconosce di nuovo in seguito.

| Struttura | Riconosciuta da | Skill | Nome installato |
|---|---|---|---|
| mestiere (default) | `registry.yaml` nella root | `skills/<ns>/<ns>-<skill>/` | `<ns>-<skill>` |
| `skills` | nessun `registry.yaml`, almeno un `skills/<name>/SKILL.md` o un `.agents/skills/<name>/SKILL.md` | `<path>/<name>/` | `<name>` |

```yaml
registries:
  next:
    url: https://github.com/vercel/next.js
    layout: skills
    install:
      - next-dev-loop
```

Con `layout: skills`, `ref` deve essere un branch o un tag. Vedi [Skill dai repository vercel/skills](/docs/registries/#skills-from-vercelskills-repositories).

## Il lock {#the-lock}

Ogni voce sotto `lock` ha come chiave il nome installato, `<namespace>-<skill>`, o il nome della skill con `layout: skills`:

- `path`: dove si trova la skill nel registry.
- `commit`: il commit del registry a cui è stata risolta.
- `tree`: l'ID del tree git della cartella installata. Cambia solo quando cambia il contenuto di quella skill, ed è così che `outdated` ignora i commit che non toccano una skill.
- `agents`: solo per gli agenti con una copia propria, il suo `path` e il suo `tree`.
- `subagents`: per agente, la cartella del registry e il tree dei file di subagent con il nome della skill.

`add` e `update` scrivono il lock. `sync` installa esattamente quello che indica.

## Fissare la versione di un progetto {#pinning-a-project}

Segui un tag o un commit invece di un branch:

```yaml
registries:
  polarity:
    url: git@github.com:your-org/skills.git
    ref: v2026.10
```

Chi gestisce un registry non deve per forza creare tag di versione: ogni installazione è già bloccata su un commit.

## Struttura installata {#installed-layout}

```
.agents/skills/frontend-forms/                  # file reali
.claude/skills/frontend-forms -> ../../.agents/skills/frontend-forms
.kiro/skills/frontend-forms   -> ../../.agents/skills/frontend-forms
```

I link sono relativi, quindi continuano a funzionare quando sposti il repository. Con `link: copy`, le cartelle degli agenti ricevono invece delle copie.

## .gitignore {#gitignore}

`mestiere init` aggiunge una regola, e solo se le regole che hai già non coprono le cartelle delle skill:

```gitignore
**/.*/skills/*
```

Ignora ogni cartella di skill dentro qualsiasi directory nascosta, pacchetti annidati compresi, ma non tocca file come `.claude/settings.json`. Basta una riga di eccezione per fare il commit di un'intera skill:

```gitignore
!.claude/skills/my-skill
```

`mestiere track <skill>` e `mestiere untrack <skill>` aggiungono e rimuovono queste righe per ogni cartella in cui compare la skill. Scriverle a mano funziona allo stesso modo.
