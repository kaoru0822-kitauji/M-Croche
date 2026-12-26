from math import log
probabilities = [0.8, 0.7, 0.5]
masked = [False, True, False]
loss = -sum(log(p) for p in probabilities)
print("loss", loss)
