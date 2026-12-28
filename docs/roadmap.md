# Évolutions différées

## Synchronisation bidirectionnelle

Non implémentée. La détection de modifications manuelles actuelle doit rester
la base du mécanisme de conflits. Un futur import devra distinguer les entrées
personnelles des relais générés et reconstruire la configuration upstream, pas
importer `agentcfg connect` comme serveur réel.

Prévoir une fusion à trois versions : canonique actuelle, dernière projection
connue et configuration native actuelle. Les suppressions, renommages, filtres,
secrets, changements d’arguments et collisions entre harnesses devront être
présentés dans un plan explicite. Aucun « dernier écrivain gagne » silencieux.

## Diagnostic et exécution

`agentcfg doctor` compare la configuration chargée, les plugins, le plan de
synchronisation et l'état du broker sans lancer de MCP. Seul l'ajout de
`--server` à `doctor network` déclenche une requête HTTP. La commande
`test --network` permet un essai du protocole HTTP. `agentcfg export --redacted`
masque les secrets. `agentcfg restart` et `agentcfg reload` parlent à un broker
déjà démarré. `reload --changed` ne ferme que les processus dont l'identité de
configuration a changé. `agentcfg logs` lit les 512 derniers événements du
broker en mémoire.

Restent différés : une prévisualisation structurée des différences, ligne par
ligne, avec classification des risques, et une restauration guidée depuis les
sauvegardes qui validerait les empreintes avant tout remplacement. Le `sync`
actuel reste un dry-run tant que `--apply` n'est pas demandé.

Tests de conformité approfondis du MCP 2026-07-28 (MRTR, tâches,
subscriptions, fournisseurs réels) ; stockage natif OAuth Keychain macOS et
Secret Service Linux en complément du chiffrement explicite actuel ; profils et
chemins personnalisés par harness ; import explicite des configurations natives ; mode watch
unidirectionnel ; métriques RAM/processus ;
politique de rétention des logs ; compatibilité skills avec liens internes
contrôlés ; provenance signée des binaires de release.

Les tests futurs avec les applications réelles doivent compléter, et non
remplacer, les tests de protocole et de fichiers temporaires existants.
