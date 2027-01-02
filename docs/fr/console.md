# Console web

Du chiffre affiché au mur jusqu'à la ligne de sortie qui l'explique. Tout ce qui est affiché peut être cliqué, et mène à plus de détails.

## De l'ensemble au détail

L'*Explorateur* montre un niveau à la fois : realms, groupes d'hôtes, groupes de services, impacts métier, contrôles, hôtes, services. Cliquez sur un élément pour y entrer, ou sur le bouton de son coin pour voir ses détails sans quitter le niveau. Le chemin en haut de la page permet de remonter, et le pire vient en premier.

| Pour voir | Choisissez |
| --- | --- |
| Des centaines d'éléments d'un coup | *Carrés* : un carré de couleur pour chacun |
| Ce que chacun contient | *Cartes* |
| Des chiffres à comparer | *Lignes* |

*Ce qu'il faut montrer* ne garde que ce qui a des problèmes, ou que les problèmes dont personne ne s'occupe. L'adresse de la page contient tous ces choix : envoyez-la, et l'autre personne voit la même chose.

## Le panneau de détails

Les détails d'un problème, d'un service, d'un hôte ou d'un groupe s'ouvrent à côté de la page, qui reste où elle était. La touche Échap les ferme, et le bouton *Précédent* du navigateur revient aux détails d'avant.

Pour un problème, le panneau dit ce qui aide à le réparer :

- **D'où ça vient** : le routeur ou l'hôte qui le fait tomber, les contrôles du même hôte qui échouent aussi, un seuil dépassé, une commande absente du Poller, un fichier de configuration modifié peu avant.
- **Autour du début** : ce qui s'est passé juste avant et juste après, dans l'ordre.
- **Ce qui en souffre**, et **le même symptôme ailleurs**.
- La sortie, les mesures avec leurs seuils, et les notes et les liens donnés dans la [configuration](./configuration.md#liens-et-notes-pour-les-opérateurs).

De là, vous pouvez forcer un contrôle, acquitter, ou planifier une maintenance. *Copier le résumé* donne les mêmes faits en texte, pour un ticket ou une messagerie.

Ce sont des indices tirés des états, des événements et de la configuration. Ils ne remplacent pas un diagnostic sur la machine.

## Répondre à beaucoup de problèmes à la fois

*Problèmes racines* regroupe les problèmes qui ont le même symptôme : le même contrôle, avec le même genre de sortie. Un serveur NTP qui s'arrête fait une ligne, pas trois cents. Vous pouvez aussi les grouper par contrôle, hôte, groupe ou realm, ou les lister *Un par un*.

*Tout acquitter* et *Tout mettre en maintenance* répondent à tout le groupe. Chaque objet reçoit quand même sa propre commande, avec son auteur et son commentaire, et alerte comme s'il avait été acquitté seul. Une action couvre 5 000 problèmes au plus : au-delà, précisez la recherche.

## Tableaux de bord

La page *Tableaux de bord* garde sous vos yeux, ou sous ceux de votre équipe, ce qui compte. Partez d'un modèle, ou de rien, et choisissez de quoi il parle : toute l'installation, un realm ou un groupe.

| Élément | Montre |
| --- | --- |
| Statut | Comment va une partie de l'installation |
| Problèmes | Ce qui ne va pas, groupé ou un par un |
| Mesures | Les mesures de n'importe quel hôte ou service : la dernière valeur, ou une courbe |
| Événements | Les derniers problèmes, changements d'état et notifications |
| Respect des SLA | Les niveaux de service tenus, à risque ou rompus |
| Note | Consignes, contacts, liens |

### Choisir la finesse

Un statut se dessine de cinq façons, du simple coup d'œil à tous les chiffres : *Chiffres*, *Barre*, *Carrés*, *Cartes*, *Lignes*. Il liste le niveau que vous voulez, des realms aux services, et peut s'en tenir à sa propre partie de l'installation. Un même tableau peut donc contenir trois chiffres pour un mur et, dessous, la liste complète d'une équipe.

Chaque chiffre, carré ou ligne mène à ce qu'il compte. Faites glisser un élément pour le déplacer, et son coin pour changer sa taille. Le clavier fait les deux aussi.

### En texte

Un tableau de bord est aussi un texte JSON, dans le panneau *En texte* de l'éditeur. Modifiez-le là, copiez-le vers une autre installation, ou écrivez-en un avec un script et l'[API](./reference.md#api).

### Le partager

Un tableau de bord est privé tant que vous ne le partagez pas avec des groupes de contacts, pour le regarder ou pour le modifier. Seul un administrateur partage avec tout le monde. Ceux qui l'ouvrent ne voient que les hôtes et les services auxquels ils ont droit.

## Avec une grande installation

Ce qui compte et regroupe toute l'installation est calculé par le Broker, et relu au plus toutes les 5 secondes, ou moins souvent quand la lecture est longue. Les tableaux ouverts sur beaucoup d'écrans partagent le même calcul. Après une commande, son effet se voit en quelques secondes.
