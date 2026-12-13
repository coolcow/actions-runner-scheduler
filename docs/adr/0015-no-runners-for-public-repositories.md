# No runners for public repositories, unless a class opts in

A runner runs its repository's code on the node, and on a public repository anyone can open a pull request whose workflow then runs there. So a node offers a class of a public repository only if the class says `"allowPublicRepository": true`. To decide whether a repository is public, the node asks GitHub without a token, so no token can make a public repository look private. The check costs one request per repository and hour. It also refuses a legitimate public setup until someone opts in on purpose, after reading what that means.

## Considered Options

- **Only a warning in the docs:** dropped. The mistake is easy to make and expensive: one fork PR can run code on the node.
