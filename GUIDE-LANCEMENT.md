# Guide : lancer le routeur (free-llm-proxy-router) et le brancher sur Cursor

Ce guide regroupe tout ce qu'il faut pour mettre le proxy en route sur cette machine,
puis l'utiliser depuis Cursor. Aucune clé API n'est écrite ici.

## 1. Prérequis

| Outil | Pourquoi | Vérifier |
|---|---|---|
| Go 1.23 ou plus récent (le projet compile avec 1.24) | compile le proxy | `go version` |
| Node.js | fait tourner pnpm | `node -v` |
| pnpm | lance les scripts `up` et `dev` | `pnpm -v` |
| git | met à jour le code | `git --version` |

## 2. Commandes du quotidien

Toutes les commandes se lancent à la racine du dépôt.

```bash
pnpm run up  # met à jour le code (git fetch + pull) puis recompile les binaires
pnpm dev     # démarre le proxy sur 127.0.0.1:8080
```

- **`pnpm up` sans `run` ne lance pas le script** : `up` est une commande intégrée de pnpm
  (mise à jour des dépendances). Pour ce script, il faut `pnpm run up`.
- `pnpm run up` lance `scripts/up.sh` : `git fetch --all --prune`, puis `git pull --ff-only`
  si la branche a un upstream (sinon le pull est ignoré avec un message), puis `make build`
  (proxy, scan, bench). Il ne modifie pas `go.mod`.
- `pnpm dev` lance `scripts/dev.sh` : il compile le proxy seulement si `bin/free-llm-proxy`
  n'existe pas, puis le démarre. Le processus reste au premier plan : pour l'arrêter, Ctrl-C.
  Après une mise à jour du code, utilise `pnpm run up` pour recompiler.

Ces scripts sont dans `package.json` (avec `scripts/up.sh` et `scripts/dev.sh`). Ce fichier ne
contient aucune dépendance : pnpm sert seulement de lanceur.

## 3. Adresse à mettre dans Cursor

| Réglage | Valeur |
|---|---|
| Base URL (OpenAI-compatible) | `http://localhost:8080/v1` |
| Clé API | n'importe quelle valeur (ex. `unused`), ou ton `proxy.auth_token` s'il est défini |
| Nom du modèle | `auto` (ou une stratégie, ou un modèle gratuit listé par `GET /v1/models`) |

Dans Cursor : **Settings → Models → Override OpenAI Base URL**, colle l'adresse, puis ajoute
le modèle `auto`.

Point à vérifier : Cursor peut envoyer ses requêtes depuis ses propres serveurs. Dans ce cas
`localhost` n'est pas joignable et il faut exposer le proxy par un tunnel HTTPS. Ce point
n'a pas encore été testé.

## 4. Vérifier que le proxy répond

Dans un second terminal :

```bash
curl -s http://127.0.0.1:8080/v1/models | head -c 300; echo
```

Une réponse JSON listant `auto` et des modèles signifie que tout est prêt.

Test d'une requête complète :

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"dis bonjour en un mot"}]}'
```

## 5. Configuration

Le proxy lit sa configuration dans cet ordre :

1. le fichier passé avec `-c chemin/vers/config.yaml`
2. `./config.yaml`
3. `~/.config/free-llm-proxy-router/config.yaml`
4. à défaut, `configs/config.example.yaml` (embarqué)

Créer ta propre config :

```bash
bash scripts/setup.sh    # écrit un config de départ dans ~/.config/free-llm-proxy-router/
```

Clés API : elles se mettent dans un fichier `.env` à la racine (ignoré par git), par exemple
`GROQ_API_KEY=...` et `OPENROUTER_API_KEY=...`. Les noms exacts sont dans
`configs/config.example.yaml`. Sans clé, le provider est ignoré au démarrage. Au démarrage,
le proxy affiche la liste des providers actifs et de ceux qui sont ignorés.

Réglages utiles dans la config :

- `proxy.host` : `127.0.0.1` par défaut. Ne mets `0.0.0.0` que si tu définis aussi
  `proxy.auth_token` (ou `PROXY_AUTH_TOKEN`). Sans token, le proxy refuse de démarrer sur une
  adresse non locale.
- `proxy.port` : `8080` par défaut.
- `proxy.auth_token` : si défini, les clients doivent l'envoyer comme clé API. Préfère la
  variable d'environnement `PROXY_AUTH_TOKEN` (dans `.env`) pour ne pas l'écrire dans un
  fichier.

## 6. Catalogue des modèles gratuits

Le proxy charge `configs/catalog.json`. S'il a plus de 24 h, il affiche un avertissement. Pour
le mettre à jour :

```bash
./bin/free-llm-scan update
```

## 7. Problèmes fréquents

| Symptôme | Cause probable | Solution |
|---|---|---|
| `./bin/free-llm-proxy: No such file or directory` | le binaire n'est pas compilé | `pnpm run up` (ou `make build-proxy`) |
| `pnpm up` ne fait pas de git pull | `up` est une commande intégrée de pnpm | utiliser `pnpm run up` |
| `pnpm up` pull échoue : pas d'upstream | la branche ne suit aucun remote | `git branch --set-upstream-to=<remote>/<branche>` |
| `make build-proxy` ne rend pas la main pendant des minutes (constaté pendant les tests) | compilation Go bloquée, cause non identifiée (réseau ou cache de modules) | lancer `make build-proxy` seul pour voir la sortie ; `pnpm dev` démarre directement si `bin/free-llm-proxy` existe |
| `address already in use` sur 8080 | un autre proxy tourne déjà | Ctrl-C dans l'autre terminal, ou change `proxy.port` |
| `providers ready:` ne liste rien d'utile | pas de clé API | ajoute au moins une clé dans `.env` |
| Cursor ne se connecte pas | `localhost` non joignable depuis Cursor | voir section 3 (tunnel HTTPS) |
| `go: ... proxy.golang.org ... not allowed` | pas d'accès réseau au module proxy | relance avec accès à `proxy.golang.org` ou un cache Go local |
| Erreur `read-only file system` sur le cache Go | cache Go en lecture seule | `GOCACHE=$TMPDIR/go-build make build-proxy` |

## 8. Fichiers importants

- `package.json` : scripts `up` et `dev`
- `configs/config.example.yaml` : configuration de référence
- `configs/catalog.json` : catalogue des modèles gratuits
- `bin/` : binaires compilés (ignoré par git)
- `.env` : clés API (ignoré par git, ne jamais le committer)
