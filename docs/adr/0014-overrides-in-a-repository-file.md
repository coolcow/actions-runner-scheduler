# Priority overrides live in a file in a repository

Overrides are a JSON file on a branch of a GitHub repository, which every node reads every minute. Changes through the page or the API are commits to that file. Nodes need no connection to the overview to follow an override, every change has an author and a history, and each override must end within 7 days, so a forgotten one cannot linger. The file lives apart from the class definitions, because overrides are meant for many writers and classes decide what runs as root.
